// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Yannic Bastian Rieger

package v1

import (
	"archive/tar"
	"encoding/json/v2"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

var (
	ErrMissingOCILayoutFile   = fmt.Errorf("missing oci-layout file")
	ErrInvalidLayoutVersion   = fmt.Errorf("invalid oci layout version")
	ErrMissingIndex           = fmt.Errorf("missing index.json")
	ErrNoManifest             = fmt.Errorf("no manifest found in index")
	ErrInvalidArtifactType    = fmt.Errorf("invalid artifact type")
	ErrInvalidConfigMediaType = fmt.Errorf("invalid config media type")
	ErrMissingRootLayer       = fmt.Errorf("missing root layer")
	ErrMissingConfigLayer     = fmt.Errorf("missing config layer")
	ErrMissingBlob            = fmt.Errorf("missing blob")
)

// Verify reads an image artifact and checks that it conforms to the
// specification: it must be a zstd-compressed tar of a valid OCI image
// layout, containing a manifest with ArtifactType, a config blob that
// satisfies the following requirements:
//   - platform set
//   - cmd set
//
// as well as having a root layer and a config layer. only the metadata
// needed for these checks is ever read into memory. The root layer is never
// read. its presence is checked by descriptor only.
func Verify(r io.ReadSeeker) error {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	meta, err := scanTar(r, func(name string) bool {
		return name == "oci-layout" || name == "index.json"
	})
	if err != nil {
		return fmt.Errorf("read tar: %w", err)
	}

	layoutData, ok := meta["oci-layout"]
	if !ok {
		return ErrMissingOCILayoutFile
	}

	var layout ocispec.ImageLayout
	if err := json.Unmarshal(layoutData, &layout); err != nil {
		return fmt.Errorf("unmarshal oci-layout: %w", err)
	}

	if layout.Version != ocispec.ImageLayoutVersion {
		return ErrInvalidLayoutVersion
	}

	indexData, ok := meta["index.json"]
	if !ok {
		return ErrMissingIndex
	}

	var index ocispec.Index
	if err := json.Unmarshal(indexData, &index); err != nil {
		return fmt.Errorf("unmarshal index.json: %w", err)
	}

	if len(index.Manifests) == 0 {
		return ErrNoManifest
	}

	manifestName := blobPath(index.Manifests[0].Digest)

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	manifestFiles, err := scanTar(r, func(name string) bool { return name == manifestName })
	if err != nil {
		return fmt.Errorf("read tar: %w", err)
	}

	manifestData, ok := manifestFiles[manifestName]
	if !ok {
		return fmt.Errorf("manifest blob: %w: %s", ErrMissingBlob, manifestName)
	}

	var manifest ocispec.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("unmarshal manifest: %w", err)
	}

	if manifest.ArtifactType != ArtifactType {
		return fmt.Errorf("%w: got %q want %q", ErrInvalidArtifactType, manifest.ArtifactType, ArtifactType)
	}

	if manifest.Config.MediaType != ManifestConfigMediaType {
		return fmt.Errorf("%w: got %q want %q", ErrInvalidConfigMediaType, manifest.Config.MediaType, ManifestConfigMediaType)
	}

	if ok := findLayerByMediaType(manifest.Layers, RootLayerMediaTypeZstd); !ok {
		return ErrMissingRootLayer
	}

	if ok := findLayerByMediaType(manifest.Layers, ConfigLayerMediaType); !ok {
		return ErrMissingConfigLayer
	}

	configName := blobPath(manifest.Config.Digest)

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}

	configFiles, err := scanTar(r, func(name string) bool { return name == configName })
	if err != nil {
		return fmt.Errorf("read tar: %w", err)
	}

	configData, ok := configFiles[configName]
	if !ok {
		return fmt.Errorf("config blob: %w: %s", ErrMissingBlob, configName)
	}

	var cfg Config
	if err := json.Unmarshal(configData, &cfg); err != nil {
		return fmt.Errorf("unmarshal config: %w", err)
	}

	if cfg.Platform == "" {
		return ErrPlatformMissing
	}

	if len(cfg.CMD) == 0 {
		return ErrCMDMissing
	}

	return nil
}

func scanTar(r io.Reader, want func(name string) bool) (map[string][]byte, error) {
	zr, err := zstd.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("zstd reader: %w", err)
	}
	defer zr.Close()

	out := map[string][]byte{}

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("tar next: %w", err)
		}

		if hdr.Typeflag != tar.TypeReg {
			continue
		}

		name := strings.TrimPrefix(path.Clean(hdr.Name), "./")

		if !want(name) {
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, fmt.Errorf("skip entry %s: %w", name, err)
			}
			continue
		}

		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("read entry %s: %w", name, err)
		}

		out[name] = content
	}

	return out, nil
}

func blobPath(dgst digest.Digest) string {
	return path.Join("blobs", dgst.Algorithm().String(), dgst.Encoded())
}

func findLayerByMediaType(layers []ocispec.Descriptor, mediaType string) bool {
	for _, l := range layers {
		if l.MediaType == mediaType {
			return true
		}
	}
	return false
}
