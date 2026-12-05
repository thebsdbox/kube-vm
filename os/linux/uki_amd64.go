//go:build linux

package linux

import (
	"bytes"
	"debug/pe"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ParseUKI prepares the embedded Linux payload for direct boot. It does not
// execute the EFI stub or authenticate the image's Secure Boot signature.
func ParseUKI(image []byte) (*Loader, error) {
	if !bytes.HasPrefix(image, []byte("MZ")) {
		return nil, errors.New("not an EFI executable")
	}
	f, err := pe.NewFile(bytes.NewReader(image))
	if err != nil {
		return nil, fmt.Errorf("invalid PE image: %w", err)
	}
	header, ok := f.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || header.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION {
		return nil, errors.New("expected an x86-64 EFI application")
	}
	sections := make(map[string][]byte)
	for _, s := range f.Sections {
		switch s.Name {
		case ".profile":
			return nil, errors.New("UKI profiles are not supported for direct boot")
		case ".linux", ".initrd", ".cmdline", ".ucode":
		default:
			continue
		}
		if _, exists := sections[s.Name]; exists {
			return nil, fmt.Errorf("duplicate UKI section %s", s.Name)
		}
		// Size includes PE file alignment padding; VirtualSize is the payload.
		start, raw, size := int(s.Offset), int(s.Size), int(s.VirtualSize)
		if start == 0 || start > len(image) || raw > len(image)-start || size > raw {
			return nil, fmt.Errorf("invalid UKI section bounds for %s", s.Name)
		}
		sections[s.Name] = image[start : start+size]
	}
	l := &Loader{Kernel: sections[".linux"], Initrd: sections[".initrd"]}
	if _, _, err := l.kernelImage(); err != nil {
		return nil, fmt.Errorf("invalid or missing UKI .linux section: %w", err)
	}
	if ucode := sections[".ucode"]; len(ucode) > 0 {
		// The early, uncompressed cpio archive precedes the main initramfs.
		aligned := (len(ucode) + 3) &^ 3
		initrd := make([]byte, aligned+len(l.Initrd))
		copy(initrd, ucode)
		copy(initrd[aligned:], l.Initrd)
		l.Initrd = initrd
	}
	cmd := bytes.TrimRight(sections[".cmdline"], "\x00")
	if !utf8.Valid(cmd) || bytes.IndexByte(cmd, 0) >= 0 {
		return nil, errors.New("invalid UKI .cmdline text")
	}
	l.Cmdline = strings.TrimSpace(string(cmd))
	return l, nil
}
