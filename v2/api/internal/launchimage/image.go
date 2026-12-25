// Package launchimage builds a deterministic OCI archive for the disposable
// guided-launch guest. It does not load, run, or otherwise authorize the image.
package launchimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	stdbinary "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"time"
)

const (
	manifestMediaType = "application/vnd.oci.image.manifest.v1+json"
	configMediaType   = "application/vnd.oci.image.config.v1+json"
	layerMediaType    = "application/vnd.oci.image.layer.v1.tar"
	revisionLabel     = "org.opencontainers.image.revision"
	refNameAnnotation = "org.opencontainers.image.ref.name"
)

var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    *platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

type imageIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	Manifests     []descriptor `json:"manifests"`
}

type imageManifest struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	Config        descriptor        `json:"config"`
	Layers        []descriptor      `json:"layers"`
	Annotations   map[string]string `json:"annotations"`
}

type imageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		User       string            `json:"User"`
		Entrypoint []string          `json:"Entrypoint"`
		Labels     map[string]string `json:"Labels"`
	} `json:"config"`
	RootFS struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// Build writes a deterministic, single-platform OCI image archive and returns
// its manifest digest. The archive is suitable for nerdctl load -i. Build only
// packages the supplied trusted binary; it does not execute any code.
func Build(out io.Writer, binary []byte, revision string) (string, error) {
	if out == nil {
		return "", fmt.Errorf("output writer is required")
	}
	if !revisionPattern.MatchString(revision) {
		return "", fmt.Errorf("revision must be exactly 40 lowercase hexadecimal characters")
	}
	if err := validateBinary(binary); err != nil {
		return "", err
	}

	layer, err := buildLayer(binary)
	if err != nil {
		return "", fmt.Errorf("build rootfs layer: %w", err)
	}
	layerDigest := digest(layer)

	config := imageConfig{Architecture: "arm64", OS: "linux"}
	config.Config.User = "65532:65532"
	config.Config.Entrypoint = []string{"/workload"}
	config.Config.Labels = map[string]string{revisionLabel: revision}
	config.RootFS.Type = "layers"
	config.RootFS.DiffIDs = []string{layerDigest}
	configBlob, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("marshal image config: %w", err)
	}
	configDigest := digest(configBlob)

	manifest := imageManifest{
		SchemaVersion: 2,
		MediaType:     manifestMediaType,
		Config: descriptor{
			MediaType: configMediaType,
			Digest:    configDigest,
			Size:      int64(len(configBlob)),
		},
		Layers: []descriptor{{
			MediaType: layerMediaType,
			Digest:    layerDigest,
			Size:      int64(len(layer)),
		}},
		Annotations: map[string]string{revisionLabel: revision},
	}
	manifestBlob, err := json.Marshal(manifest)
	if err != nil {
		return "", fmt.Errorf("marshal image manifest: %w", err)
	}
	manifestDigest := digest(manifestBlob)

	index := imageIndex{
		SchemaVersion: 2,
		Manifests: []descriptor{{
			MediaType: manifestMediaType,
			Digest:    manifestDigest,
			Size:      int64(len(manifestBlob)),
			Platform:  &platform{Architecture: "arm64", OS: "linux"},
			Annotations: map[string]string{
				refNameAnnotation: "docker.io/library/norn-local:" + revision,
			},
		}},
	}
	indexBlob, err := json.Marshal(index)
	if err != nil {
		return "", fmt.Errorf("marshal image index: %w", err)
	}

	blobs := map[string][]byte{
		configDigest:   configBlob,
		layerDigest:    layer,
		manifestDigest: manifestBlob,
	}
	if err := writeArchive(out, indexBlob, blobs); err != nil {
		return "", fmt.Errorf("write OCI archive: %w", err)
	}
	return manifestDigest, nil
}

func validateBinary(binary []byte) error {
	const (
		elfHeaderSize       = 64
		programHeaderSize   = 56
		elfClass64          = 2
		elfDataLittleEndian = 1
		elfVersionCurrent   = 1
		elfOSABINone        = 0
		elfOSABILinux       = 3
		elfTypeExecutable   = 2
		elfTypeShared       = 3
		elfMachineAArch64   = 183
		programTypeLoad     = 1
		programTypeDynamic  = 2
		programTypeInterp   = 3
		programFlagExecute  = 1
		dynamicTagNull      = 0
		dynamicTagNeeded    = 1
	)

	if len(binary) < elfHeaderSize || !bytes.Equal(binary[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return fmt.Errorf("binary must be an ELF executable")
	}
	if binary[4] != elfClass64 || binary[5] != elfDataLittleEndian || binary[6] != elfVersionCurrent || stdbinary.LittleEndian.Uint16(binary[18:20]) != elfMachineAArch64 {
		return fmt.Errorf("binary must target 64-bit little-endian Linux arm64")
	}
	if binary[7] != elfOSABINone && binary[7] != elfOSABILinux {
		return fmt.Errorf("binary must target Linux")
	}
	elfType := stdbinary.LittleEndian.Uint16(binary[16:18])
	if elfType != elfTypeExecutable && elfType != elfTypeShared {
		return fmt.Errorf("binary must be an executable ELF image")
	}
	if stdbinary.LittleEndian.Uint32(binary[20:24]) != elfVersionCurrent || stdbinary.LittleEndian.Uint16(binary[52:54]) < elfHeaderSize {
		return fmt.Errorf("binary has an invalid ELF header")
	}

	entry := stdbinary.LittleEndian.Uint64(binary[24:32])
	programOffset := stdbinary.LittleEndian.Uint64(binary[32:40])
	programEntrySize := uint64(stdbinary.LittleEndian.Uint16(binary[54:56]))
	programCount := uint64(stdbinary.LittleEndian.Uint16(binary[56:58]))
	if programCount == 0 || programCount == 0xffff || programEntrySize < programHeaderSize || !validRange(programOffset, programEntrySize, programCount, uint64(len(binary))) {
		return fmt.Errorf("binary has an invalid ELF program table")
	}

	entryInExecutableSegment := false
	for index := uint64(0); index < programCount; index++ {
		start := programOffset + index*programEntrySize
		program := binary[start : start+programHeaderSize]
		programType := stdbinary.LittleEndian.Uint32(program[0:4])
		if programType == programTypeInterp {
			return fmt.Errorf("binary must be static: ELF interpreter is present")
		}
		flags := stdbinary.LittleEndian.Uint32(program[4:8])
		offset := stdbinary.LittleEndian.Uint64(program[8:16])
		virtualAddress := stdbinary.LittleEndian.Uint64(program[16:24])
		fileSize := stdbinary.LittleEndian.Uint64(program[32:40])
		memorySize := stdbinary.LittleEndian.Uint64(program[40:48])
		if programType == programTypeLoad {
			if fileSize > memorySize || !validRange(offset, 1, fileSize, uint64(len(binary))) {
				return fmt.Errorf("binary has an invalid ELF load segment")
			}
			if flags&programFlagExecute != 0 && entry >= virtualAddress && entry-virtualAddress < fileSize {
				entryInExecutableSegment = true
			}
		}
		if programType == programTypeDynamic {
			if !validRange(offset, 1, fileSize, uint64(len(binary))) || fileSize%16 != 0 {
				return fmt.Errorf("binary has an invalid ELF dynamic segment")
			}
			terminated := false
			for dynamicOffset := uint64(0); dynamicOffset < fileSize; dynamicOffset += 16 {
				tag := int64(stdbinary.LittleEndian.Uint64(binary[offset+dynamicOffset : offset+dynamicOffset+8]))
				if tag == dynamicTagNull {
					terminated = true
					break
				}
				if tag == dynamicTagNeeded {
					return fmt.Errorf("binary must be static: dynamic dependencies are present")
				}
			}
			if !terminated {
				return fmt.Errorf("binary has an invalid ELF dynamic segment")
			}
		}
	}
	if !entryInExecutableSegment {
		return fmt.Errorf("binary has no executable arm64 entry segment")
	}
	return nil
}

func validRange(offset, size, count, total uint64) bool {
	if count != 0 && size > (^uint64(0))/count {
		return false
	}
	length := size * count
	return offset <= total && length <= total-offset
}

func buildLayer(binary []byte) ([]byte, error) {
	var buffer bytes.Buffer
	tw := tar.NewWriter(&buffer)
	if err := writeTarEntry(tw, &tar.Header{
		Name:     "tmp/",
		Mode:     0o1777,
		Typeflag: tar.TypeDir,
	}, nil); err != nil {
		return nil, err
	}
	if err := writeTarEntry(tw, &tar.Header{
		Name:     "workload",
		Mode:     0o555,
		Uid:      65532,
		Gid:      65532,
		Size:     int64(len(binary)),
		Typeflag: tar.TypeReg,
	}, binary); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeArchive(out io.Writer, index []byte, blobs map[string][]byte) error {
	tw := tar.NewWriter(out)
	entries := []struct {
		name string
		mode int64
		kind byte
		data []byte
	}{
		{name: "blobs/", mode: 0o755, kind: tar.TypeDir},
		{name: "blobs/sha256/", mode: 0o755, kind: tar.TypeDir},
		{name: "index.json", mode: 0o444, kind: tar.TypeReg, data: index},
		{name: "oci-layout", mode: 0o444, kind: tar.TypeReg, data: []byte(`{"imageLayoutVersion":"1.0.0"}`)},
	}
	digests := make([]string, 0, len(blobs))
	for value := range blobs {
		digests = append(digests, value)
	}
	sort.Strings(digests)
	for _, value := range digests {
		entries = append(entries, struct {
			name string
			mode int64
			kind byte
			data []byte
		}{
			name: "blobs/sha256/" + value[len("sha256:"):],
			mode: 0o444,
			kind: tar.TypeReg,
			data: blobs[value],
		})
	}

	for _, entry := range entries {
		if err := writeTarEntry(tw, &tar.Header{
			Name:     entry.name,
			Mode:     entry.mode,
			Size:     int64(len(entry.data)),
			Typeflag: entry.kind,
		}, entry.data); err != nil {
			return err
		}
	}
	return tw.Close()
}

func writeTarEntry(tw *tar.Writer, header *tar.Header, data []byte) error {
	header.Format = tar.FormatUSTAR
	header.ModTime = time.Unix(0, 0).UTC()
	header.AccessTime = time.Time{}
	header.ChangeTime = time.Time{}
	header.Uname = ""
	header.Gname = ""
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	_, err := tw.Write(data)
	return err
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
