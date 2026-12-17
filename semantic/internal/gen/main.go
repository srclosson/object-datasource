// Command gen regenerates semantic/generated/semconv.json from a pinned
// OpenTelemetry semantic-conventions release (docs/verbs-layer.md §10a).
//
//	go run ./semantic/internal/gen                  # the pinned version
//	go run ./semantic/internal/gen -version 1.47.0  # bump the pin
//
// It runs at development time only; its output is committed and embedded.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/srclosson/object-datasource/semantic"
)

// pinnedVersion is the semantic-conventions release the vocabulary tracks.
// Bumping it is a reviewed change: regenerate, read the diff, run the tests.
const pinnedVersion = "1.46.0"

const archiveURL = "https://github.com/open-telemetry/semantic-conventions/archive/refs/tags/v%s.tar.gz"

func main() {
	version := flag.String("version", pinnedVersion, "semantic-conventions version to generate from")
	out := flag.String("out", "semantic/generated/semconv.json", "output file")
	flag.Parse()
	if err := run(*version, *out); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(version, out string) error {
	url := fmt.Sprintf(archiveURL, version)
	archive, err := download(url)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(archive)
	hash := hex.EncodeToString(sum[:])
	if err := checkPin(out, version, hash); err != nil {
		return err
	}
	files, err := modelFiles(archive)
	if err != nil {
		return err
	}
	attrs, metrics, err := parseModel(files)
	if err != nil {
		return err
	}
	f := semantic.File{Semconv: version, Source: url, SHA256: hash, Attributes: attrs, Metrics: metrics}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("semconv %s: %d attributes, %d metrics -> %s\n", version, len(attrs), len(metrics), out)
	return nil
}

func download(url string) ([]byte, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// checkPin refuses to regenerate a version already in the output from an
// archive with a different hash: the same release must give the same bytes.
func checkPin(out, version, hash string) error {
	b, err := os.ReadFile(out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var prev semantic.File
	if err := json.Unmarshal(b, &prev); err != nil {
		return nil // an unreadable file is replaced
	}
	if prev.Semconv == version && prev.SHA256 != "" && prev.SHA256 != hash {
		return fmt.Errorf("semconv %s archive hash changed (%s, was %s); refusing to regenerate", version, hash, prev.SHA256)
	}
	return nil
}

// modelFiles reads the YAML under the archive's model/ directory.
func modelFiles(archive []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, ".yaml") {
			continue
		}
		// semantic-conventions-<version>/model/<namespace>/….yaml
		_, rest, ok := strings.Cut(filepath.ToSlash(h.Name), "/")
		if !ok || !strings.HasPrefix(rest, "model/") {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 8<<20))
		if err != nil {
			return nil, err
		}
		files[rest] = b
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("archive has no model/*.yaml files")
	}
	return files, nil
}
