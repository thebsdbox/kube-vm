package diskimage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
)

type inspectionExtent struct {
	logical, physical, length int64
	unwritten                 bool
}

// Do not use go-diskfs's File.Read for forensic hashes: that reader does not
// correctly handle sparse holes or the ext4 unwritten-extent length bit.
func hashExt4File(ctx context.Context, raw []byte, size int64, layout ext4Layout, diskSize int64) (string, error) {
	flags := binary.LittleEndian.Uint32(raw[32:])
	if flags&(0x4|0x800|0x10000000) != 0 { // compressed, encrypted, inline data
		return "", fmt.Errorf("compressed, encrypted or inline file data is unsupported")
	}
	if flags&0x80000 == 0 {
		return "", fmt.Errorf("non-extent file data is unsupported")
	}
	extents, err := inspectionExtents(ctx, raw[40:100], layout, diskSize)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	zeros := make([]byte, 128<<10)
	writeZeros := func(length int64) error {
		for length > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(length, int64(len(zeros)))
			if _, err := hash.Write(zeros[:n]); err != nil {
				return err
			}
			length -= n
		}
		return nil
	}
	position := int64(0)
	for _, extent := range extents {
		if position >= size {
			break
		}
		if extent.logical > position {
			end := min(extent.logical, size)
			if err := writeZeros(end - position); err != nil {
				return "", err
			}
			position = end
		}
		if position >= size {
			break
		}
		length := min(extent.length, size-position)
		if extent.unwritten {
			if err := writeZeros(length); err != nil {
				return "", err
			}
		} else {
			reader := io.NewSectionReader(layout.reader, extent.physical, length)
			n, err := io.CopyBuffer(hash, contextReader{ctx, reader}, make([]byte, 128<<10))
			if err != nil {
				return "", err
			}
			if n != length {
				return "", io.ErrUnexpectedEOF
			}
		}
		position += length
	}
	if err := writeZeros(size - position); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func inspectionExtents(ctx context.Context, root []byte, layout ext4Layout, diskSize int64) ([]inspectionExtent, error) {
	extents := make([]inspectionExtent, 0)
	visited := make(map[uint64]bool)
	var walk func([]byte, int, uint64, uint64) error
	walk = func(node []byte, expectedDepth int, lower, upper uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(node) < 12 || binary.LittleEndian.Uint16(node[:2]) != 0xf30a {
			return fmt.Errorf("invalid extent header")
		}
		count, maximum, depth := int(binary.LittleEndian.Uint16(node[2:4])), int(binary.LittleEndian.Uint16(node[4:6])), int(binary.LittleEndian.Uint16(node[6:8]))
		if depth > 5 || (expectedDepth >= 0 && depth != expectedDepth) || maximum == 0 || maximum > (len(node)-12)/12 || count > maximum || (depth > 0 && count == 0) {
			return fmt.Errorf("invalid extent tree geometry")
		}
		previous := lower
		for i := 0; i < count; i++ {
			entry := node[12+i*12 : 24+i*12]
			logical := uint64(binary.LittleEndian.Uint32(entry[:4]))
			if logical < lower || logical >= upper || (i > 0 && logical <= previous) {
				return fmt.Errorf("unordered or out-of-range extent")
			}
			previous = logical
			if depth == 0 {
				length := uint64(binary.LittleEndian.Uint16(entry[4:6]))
				// ext4 reserves 0x8000 for an INITIALIZED 32768-block
				// extent. Only values greater than 0x8000 are unwritten.
				unwritten := length > 32768
				if unwritten {
					length -= 32768
				}
				physical := uint64(binary.LittleEndian.Uint32(entry[8:12])) | uint64(binary.LittleEndian.Uint16(entry[6:8]))<<32
				if length == 0 || logical+length > upper || physical == 0 || physical > uint64(diskSize/layout.blockSize) || length > uint64(diskSize/layout.blockSize)-physical {
					return fmt.Errorf("invalid extent bounds")
				}
				extent := inspectionExtent{
					logical:   int64(logical) * layout.blockSize,
					physical:  int64(physical) * layout.blockSize,
					length:    int64(length) * layout.blockSize,
					unwritten: unwritten,
				}
				if len(extents) > 0 {
					last := extents[len(extents)-1]
					if extent.logical < last.logical+last.length {
						return fmt.Errorf("overlapping file extents")
					}
				}
				if len(extents) >= 1000000 {
					return fmt.Errorf("extent inspection limit exceeded")
				}
				extents = append(extents, extent)
			} else {
				block := uint64(binary.LittleEndian.Uint32(entry[4:8])) | uint64(binary.LittleEndian.Uint16(entry[8:10]))<<32
				if block == 0 || block >= uint64(diskSize/layout.blockSize) || visited[block] || len(visited) >= 1000000 {
					return fmt.Errorf("invalid or cyclic extent index")
				}
				visited[block] = true
				child := make([]byte, layout.blockSize)
				if _, err := layout.reader.ReadAt(child, int64(block)*layout.blockSize); err != nil {
					return err
				}
				end := upper
				if i+1 < count {
					end = uint64(binary.LittleEndian.Uint32(node[24+i*12 : 28+i*12]))
				}
				if end <= logical {
					return fmt.Errorf("unordered extent indexes")
				}
				if err := walk(child, depth-1, logical, end); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, -1, 0, 1<<32); err != nil {
		return nil, err
	}
	return extents, nil
}

func inspectXattrStorage(ctx context.Context, raw []byte, layout ext4Layout, diskSize int64) (string, error) {
	hash := sha256.New()
	found := false
	start := 128 + int(binary.LittleEndian.Uint16(raw[128:]))
	if start+4 <= len(raw) && binary.LittleEndian.Uint32(raw[start:start+4]) == 0xea020000 {
		found = true
		_, _ = hash.Write([]byte("inline\x00"))
		_, _ = hash.Write(raw[start:])
	}
	block := uint64(binary.LittleEndian.Uint32(raw[104:])) | uint64(binary.LittleEndian.Uint16(raw[118:]))<<32
	if block != 0 {
		if block >= uint64(diskSize/layout.blockSize) {
			return "", fmt.Errorf("invalid xattr block")
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		data := make([]byte, layout.blockSize)
		if _, err := layout.reader.ReadAt(data, int64(block)*layout.blockSize); err != nil {
			return "", err
		}
		if binary.LittleEndian.Uint32(data[:4]) != 0xea020000 {
			return "", fmt.Errorf("invalid xattr block magic")
		}
		found = true
		_, _ = hash.Write([]byte("external\x00"))
		_, _ = hash.Write(data)
	}
	if !found {
		return "", nil
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}