package launchimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	stdbinary "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestBuildProducesCorrectOCIArchive(t *testing.T) {
	binary := elfFixture(t, elfOptions{})
	var output bytes.Buffer
	manifestDigest, err := Build(&output, binary, testRevision)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.HasPrefix(manifestDigest, "sha256:") || len(manifestDigest) != len("sha256:")+64 {
		t.Fatalf("manifest digest = %q", manifestDigest)
	}

	files, headers := readTar(t, output.Bytes())
	if got := string(files["oci-layout"]); got != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("oci-layout = %q", got)
	}
	if headers["blobs/"].Typeflag != tar.TypeDir || headers["blobs/sha256/"].Typeflag != tar.TypeDir {
		t.Fatalf("OCI blob directories missing: %#v", headers)
	}

	var index imageIndex
	decodeJSON(t, files["index.json"], &index)
	if index.SchemaVersion != 2 || len(index.Manifests) != 1 {
		t.Fatalf("index = %#v", index)
	}
	manifestDescriptor := index.Manifests[0]
	if manifestDescriptor.Digest != manifestDigest || manifestDescriptor.MediaType != manifestMediaType || manifestDescriptor.Platform == nil || *manifestDescriptor.Platform != (platform{Architecture: "arm64", OS: "linux"}) {
		t.Fatalf("manifest descriptor = %#v", manifestDescriptor)
	}
	wantTag := "docker.io/library/norn-local:" + testRevision
	if manifestDescriptor.Annotations[refNameAnnotation] != wantTag {
		t.Fatalf("tag annotation = %#v", manifestDescriptor.Annotations)
	}

	manifestBlob := blob(t, files, manifestDescriptor)
	var manifest imageManifest
	decodeJSON(t, manifestBlob, &manifest)
	if manifest.SchemaVersion != 2 || manifest.MediaType != manifestMediaType || len(manifest.Layers) != 1 {
		t.Fatalf("manifest = %#v", manifest)
	}
	if manifest.Annotations[revisionLabel] != testRevision {
		t.Fatalf("manifest annotations = %#v", manifest.Annotations)
	}

	configBlob := blob(t, files, manifest.Config)
	var config imageConfig
	decodeJSON(t, configBlob, &config)
	if config.Architecture != "arm64" || config.OS != "linux" || config.Config.User != "65532:65532" {
		t.Fatalf("config identity = %#v", config)
	}
	if !reflect.DeepEqual(config.Config.Entrypoint, []string{"/workload"}) {
		t.Fatalf("entrypoint = %#v", config.Config.Entrypoint)
	}
	if config.Config.Labels[revisionLabel] != testRevision {
		t.Fatalf("config labels = %#v", config.Config.Labels)
	}
	if config.RootFS.Type != "layers" || !reflect.DeepEqual(config.RootFS.DiffIDs, []string{manifest.Layers[0].Digest}) {
		t.Fatalf("rootfs = %#v", config.RootFS)
	}

	layerBlob := blob(t, files, manifest.Layers[0])
	layerFiles, layerHeaders := readTar(t, layerBlob)
	tmp := layerHeaders["tmp/"]
	if tmp.Typeflag != tar.TypeDir || tmp.Mode != 0o1777 {
		t.Fatalf("tmp header = %#v", tmp)
	}
	workload := layerHeaders["workload"]
	if workload.Typeflag != tar.TypeReg || workload.Mode != 0o555 || workload.Uid != 65532 || workload.Gid != 65532 {
		t.Fatalf("workload header = %#v", workload)
	}
	if !bytes.Equal(layerFiles["workload"], binary) {
		t.Fatal("embedded workload differs from input")
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	binary := elfFixture(t, elfOptions{})
	var first, second bytes.Buffer
	firstDigest, err := Build(&first, binary, testRevision)
	if err != nil {
		t.Fatal(err)
	}
	secondDigest, err := Build(&second, append([]byte(nil), binary...), testRevision)
	if err != nil {
		t.Fatal(err)
	}
	if firstDigest != secondDigest || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatalf("build changed: digest %q / %q, archive equal %v", firstDigest, secondDigest, bytes.Equal(first.Bytes(), second.Bytes()))
	}
}

func TestBuildRejectsInvalidInputsBeforeWriting(t *testing.T) {
	valid := elfFixture(t, elfOptions{})
	tests := map[string]struct {
		binary   []byte
		revision string
	}{
		"empty binary":          {binary: nil, revision: testRevision},
		"not ELF":               {binary: []byte("not an elf"), revision: testRevision},
		"wrong architecture":    {binary: elfFixture(t, elfOptions{machine: 62}), revision: testRevision},
		"non-Linux ABI":         {binary: elfFixture(t, elfOptions{osABI: 9}), revision: testRevision},
		"non-executable type":   {binary: elfFixture(t, elfOptions{elfType: 1}), revision: testRevision},
		"dynamic interpreter":   {binary: elfFixture(t, elfOptions{interpreter: true}), revision: testRevision},
		"dynamic dependency":    {binary: elfFixture(t, elfOptions{needed: true}), revision: testRevision},
		"missing program table": {binary: valid[:64], revision: testRevision},
		"uppercase revision":    {binary: valid, revision: strings.ToUpper(testRevision)},
		"short revision":        {binary: valid, revision: testRevision[:39]},
		"non-hex revision":      {binary: valid, revision: strings.Repeat("g", 40)},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			digest, err := Build(&output, test.binary, test.revision)
			if err == nil || digest != "" {
				t.Fatalf("Build digest = %q, error = %v", digest, err)
			}
			if output.Len() != 0 {
				t.Fatalf("invalid input wrote %d bytes", output.Len())
			}
		})
	}

	if digest, err := Build(nil, valid, testRevision); err == nil || digest != "" {
		t.Fatalf("nil writer digest = %q, error = %v", digest, err)
	}
}

func TestBuildReportsWriterFailure(t *testing.T) {
	digest, err := Build(errorWriter{}, elfFixture(t, elfOptions{}), testRevision)
	if err == nil || digest != "" || !strings.Contains(err.Error(), "write OCI archive") {
		t.Fatalf("Build digest = %q, error = %v", digest, err)
	}
}

type elfOptions struct {
	machine     uint16
	osABI       byte
	elfType     uint16
	interpreter bool
	needed      bool
}

func elfFixture(t *testing.T, options elfOptions) []byte {
	t.Helper()
	if options.machine == 0 {
		options.machine = 183
	}
	if options.elfType == 0 {
		options.elfType = 2
	}
	programCount := 1
	if options.interpreter {
		programCount++
	}
	if options.needed {
		programCount++
	}
	headerSize := 64 + programCount*56
	dynamicSize := 0
	if options.needed {
		dynamicSize = 32
	}
	data := make([]byte, headerSize+dynamicSize)
	copy(data, []byte{0x7f, 'E', 'L', 'F'})
	data[4] = 2
	data[5] = 1
	data[6] = 1
	data[7] = options.osABI
	stdbinary.LittleEndian.PutUint16(data[16:18], options.elfType)
	stdbinary.LittleEndian.PutUint16(data[18:20], options.machine)
	stdbinary.LittleEndian.PutUint32(data[20:24], 1)
	stdbinary.LittleEndian.PutUint64(data[24:32], 0x10000)
	stdbinary.LittleEndian.PutUint64(data[32:40], 64)
	stdbinary.LittleEndian.PutUint16(data[52:54], 64)
	stdbinary.LittleEndian.PutUint16(data[54:56], 56)
	stdbinary.LittleEndian.PutUint16(data[56:58], uint16(programCount))

	load := data[64:120]
	stdbinary.LittleEndian.PutUint32(load[0:4], 1)
	stdbinary.LittleEndian.PutUint32(load[4:8], 5)
	stdbinary.LittleEndian.PutUint64(load[16:24], 0x10000)
	stdbinary.LittleEndian.PutUint64(load[32:40], uint64(len(data)))
	stdbinary.LittleEndian.PutUint64(load[40:48], uint64(len(data)))
	next := 120
	if options.interpreter {
		stdbinary.LittleEndian.PutUint32(data[next:next+4], 3)
		next += 56
	}
	if options.needed {
		dynamic := data[next : next+56]
		stdbinary.LittleEndian.PutUint32(dynamic[0:4], 2)
		stdbinary.LittleEndian.PutUint64(dynamic[8:16], uint64(headerSize))
		stdbinary.LittleEndian.PutUint64(dynamic[32:40], uint64(dynamicSize))
		stdbinary.LittleEndian.PutUint64(data[headerSize:headerSize+8], 1)
	}
	return data
}

func readTar(t *testing.T, data []byte) (map[string][]byte, map[string]tar.Header) {
	t.Helper()
	files := map[string][]byte{}
	headers := map[string]tar.Header{}
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read tar entry %q: %v", header.Name, err)
		}
		files[header.Name] = content
		headers[header.Name] = *header
	}
	return files, headers
}

func blob(t *testing.T, files map[string][]byte, descriptor descriptor) []byte {
	t.Helper()
	parts := strings.Split(descriptor.Digest, ":")
	if len(parts) != 2 || parts[0] != "sha256" {
		t.Fatalf("invalid descriptor digest %q", descriptor.Digest)
	}
	data, ok := files["blobs/sha256/"+parts[1]]
	if !ok {
		t.Fatalf("blob %q missing", descriptor.Digest)
	}
	if int64(len(data)) != descriptor.Size {
		t.Fatalf("blob %q size = %d, descriptor = %d", descriptor.Digest, len(data), descriptor.Size)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != parts[1] {
		t.Fatalf("blob %q hashes to %q", descriptor.Digest, got)
	}
	return data
}

func decodeJSON(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, data)
	}
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) {
	return 0, errors.New("injected write failure")
}
