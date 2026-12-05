package vmconfig

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kube-vm/os/linux"
	"kube-vm/vmm"
)

type ukiSection struct {
	name string
	data []byte
}

func testUKI(t *testing.T, sections ...ukiSection) []byte {
	t.Helper()
	var image bytes.Buffer
	write := func(v any) {
		t.Helper()
		if err := binary.Write(&image, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	dos := make([]byte, 64)
	copy(dos, "MZ")
	dos[0x3c] = 64
	image.Write(dos)
	image.WriteString("PE\x00\x00")
	opt := pe.OptionalHeader64{Magic: 0x20b, Subsystem: pe.IMAGE_SUBSYSTEM_EFI_APPLICATION, NumberOfRvaAndSizes: 16}
	write(pe.FileHeader{Machine: pe.IMAGE_FILE_MACHINE_AMD64, NumberOfSections: uint16(len(sections)), SizeOfOptionalHeader: uint16(binary.Size(opt))})
	write(opt)
	offset := image.Len() + len(sections)*binary.Size(pe.SectionHeader32{})
	var payload bytes.Buffer
	for _, s := range sections {
		rawSize := (len(s.data) + 511) &^ 511
		h := pe.SectionHeader32{VirtualSize: uint32(len(s.data)), SizeOfRawData: uint32(rawSize), PointerToRawData: uint32(offset + payload.Len())}
		copy(h.Name[:], s.name)
		write(h)
		payload.Write(s.data)
		payload.Write(bytes.Repeat([]byte{0xff}, rawSize-len(s.data)))
	}
	image.Write(payload.Bytes())
	return image.Bytes()
}

func testLinuxSection(t *testing.T) ukiSection {
	t.Helper()
	p := linux.BootParams{Hdr: linux.SetupHeader{Header: linux.SetupHeaderMagic, SetupSects: 7, Syssize: 2, Xloadflags: 1, InitrdAddrMax: 4 << 20}}
	header, err := p.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return ukiSection{".linux", append(header, bytes.Repeat([]byte{0xab}, 32)...)}
}

func TestUKIDirectBoot(t *testing.T) {
	kernel := testLinuxSection(t)
	for _, tc := range []struct{ name, embedded, override, want string }{
		{"embedded", "root=LABEL=system quiet\x00", "", "root=LABEL=system quiet"},
		{"override", "root=wrong", "root=override", "root=override"},
		{"fallback", "", "", DefaultVirtioConsoleCmdline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "linux#current.efi")
			sections := []ukiSection{kernel, {".ucode", []byte("abc")}, {".initrd", []byte("initrd")}}
			if tc.embedded != "" {
				sections = append(sections, ukiSection{".cmdline", []byte(tc.embedded)})
			}
			if err := os.WriteFile(path, testUKI(t, sections...), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := Build(Options{UKIPath: path, Cmdline: tc.override})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.SnapshotConfig.UKIPath != path || cfg.SnapshotConfig.KernelPath != "" || cfg.SnapshotConfig.Cmdline != tc.want {
				t.Fatalf("boot metadata: %+v", cfg.SnapshotConfig)
			}
			mem := make([]byte, 4<<20)
			if err := cfg.Loader.LoadMemory(vmm.VMInfo{NumCPU: 1}, mem); err != nil {
				t.Fatal(err)
			}
			var boot linux.BootParams
			if err := boot.UnmarshalBinary(mem[0x10000:]); err != nil {
				t.Fatal(err)
			}
			h := boot.Hdr
			if !bytes.Equal(mem[0x100000:0x100020], kernel.data[linux.ZeropageSize:]) ||
				string(mem[h.RamdiskImage:h.RamdiskImage+h.RamdiskSize]) != "abc\x00initrd" ||
				string(mem[h.CmdLinePtr:h.CmdLinePtr+h.CmdlineSize]) != tc.want+"\x00" {
				t.Fatal("kernel, initrd or command line differs from the selected UKI payload")
			}
		})
	}
}

func TestUKIRejectsInvalidImages(t *testing.T) {
	kernel := testLinuxSection(t)
	valid := testUKI(t, kernel)
	if l, err := linux.ParseUKI(valid); err != nil || len(l.Initrd) != 0 {
		t.Fatalf("kernel-only UKI: loader=%v, err=%v", l, err)
	}
	for _, tc := range []struct {
		name, reason string
		image        []byte
	}{
		{"not PE", "EFI", kernel.data},
		{"missing kernel", ".linux", testUKI(t, ukiSection{".text", []byte("stub")})},
		{"bad kernel", "bzImage", testUKI(t, ukiSection{".linux", []byte("invalid")})},
		{"short kernel", "size", testUKI(t, ukiSection{".linux", kernel.data[:linux.ZeropageSize]})},
		{"truncated section", "bounds", valid[:len(valid)-1]},
		{"duplicate section", "duplicate", testUKI(t, kernel, kernel)},
		{"profile", "profile", testUKI(t, kernel, ukiSection{".profile", []byte("ID=other")})},
		{"bad command line", ".cmdline", testUKI(t, kernel, ukiSection{".cmdline", []byte("a\x00b")})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := linux.ParseUKI(tc.image); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("got %v, want %q", err, tc.reason)
			}
		})
	}
}

func TestUKICheckpointSkipsBootImage(t *testing.T) {
	path, saved := snapshotFixture(t)
	saved.Config.KernelPath, saved.Config.InitrdPath, saved.Config.UKIPath = "", "", "/missing/original.efi"
	cfg, _, err := Build(Options{SnapshotPath: path, Snapshot: saved})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Loader != nil || cfg.SnapshotConfig.UKIPath != saved.Config.UKIPath {
		t.Fatal("UKI checkpoint lost its boot source or installed a boot loader")
	}
}
