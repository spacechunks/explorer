// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Yannic Bastian Rieger

package v1

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	"github.com/spacechunks/image/internal/tarhelper"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/oci"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

var (
	ErrPlatformMissing = fmt.Errorf("platform must be specified in the image config")
	ErrCMDMissing      = fmt.Errorf("cmd must be specified in the image config")
)

func FromDirectory(path string, w io.Writer, cfg Config, opts ...CreateOption) error {
	ctx := context.Background()

	if cfg.Platform == "" {
		return ErrPlatformMissing
	}

	if len(cfg.CMD) == 0 {
		return ErrCMDMissing
	}

	op := defaultOpts
	for _, o := range opts {
		o(&op)
	}

	tmp, err := os.MkdirTemp("", "chunks-image-build-*")
	if err != nil {
		return fmt.Errorf("create tmp dir: %w", err)
	}

	defer os.RemoveAll(tmp) // TODO: log if error

	if err := writeOCILayout(ctx, tmp, path, cfg, op.Tag); err != nil {
		return fmt.Errorf("write oci layout: %w", err)
	}

	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(op.ZstdCompressionLevel))
	if err != nil {
		return fmt.Errorf("zstd writer: %w", err)
	}

	tw := tar.NewWriter(zw)

	if err := tarhelper.TarDir(tw, tmp); err != nil {
		tw.Close()
		zw.Close()
		return fmt.Errorf("tar dir: %w", err)
	}

	if err := tw.Close(); err != nil {
		zw.Close()
		return fmt.Errorf("close tar writer: %w", err)
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("close zstd writer: %w", err)
	}

	return nil
}

func writeOCILayout(ctx context.Context, location string, rootLayerSrcDir string, cfg Config, tag string) error {
	store, err := oci.New(location)
	if err != nil {
		return fmt.Errorf("oci store: %w", err)
	}

	configBlob, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	// push config layer

	digester := digest.Canonical.Digester()
	if _, err := digester.Hash().Write(configBlob); err != nil {
		return fmt.Errorf("write config digest: %w", err)
	}

	cfgLayerDesc := ocispec.Descriptor{
		MediaType: ConfigLayerMediaType,
		Digest:    digester.Digest(),
		Size:      int64(len(configBlob)),
		Annotations: map[string]string{
			"org.opencontainers.image.title": "image-config.json",
		},
	}

	if err := store.Push(ctx, cfgLayerDesc, bytes.NewReader(configBlob)); err != nil {
		return fmt.Errorf("push cfg layer: %w", err)
	}

	// push manifest config

	manifestCfgDesc := ocispec.Descriptor{
		MediaType: ManifestConfigMediaType,
		Digest:    digester.Digest(),
		Size:      int64(len(configBlob)),
	}

	// push server root layer

	blob, err := os.CreateTemp("", "blob_*")
	if err != nil {
		return fmt.Errorf("create blob: %w", err)
	}

	defer blob.Close()
	defer os.Remove(blob.Name()) // TODO: log if error

	rootDesc, err := writeZstdTarLayer(blob, rootLayerSrcDir, RootLayerMediaTypeZstd)
	if err != nil {
		return fmt.Errorf("write zstd layer: %w", err)
	}

	if _, err := blob.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek blob: %w", err)
	}

	if err := store.Push(ctx, rootDesc, blob); err != nil {
		return fmt.Errorf("push root blob: %w", err)
	}

	created := cfg.Created
	if created == "" {
		created = time.Now().Format(time.RFC3339)
	}

	manifestDesc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, ArtifactType, oras.PackManifestOptions{
		Layers: []ocispec.Descriptor{
			rootDesc,
			cfgLayerDesc,
		},
		ConfigDescriptor: &manifestCfgDesc,
		ManifestAnnotations: map[string]string{
			ocispec.AnnotationCreated: created,
		},
	})
	if err != nil {
		return fmt.Errorf("pack manifest: %w", err)
	}

	if err := store.Tag(ctx, manifestDesc, tag); err != nil {
		return fmt.Errorf("tag manifest: %w", err)
	}

	return nil
}

func writeZstdTarLayer(w io.Writer, dir string, mediaType string) (ocispec.Descriptor, error) {
	var (
		compressedDigester = digest.Canonical.Digester()
		counter            = &countingWriter{}
		dst                = io.MultiWriter(w, compressedDigester.Hash(), counter)
	)

	zw, err := zstd.NewWriter(dst, zstd.WithEncoderLevel(zstd.SpeedDefault))
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("zstd writer: %w", err)
	}

	tw := tar.NewWriter(zw)

	if err := tarhelper.TarDir(tw, dir); err != nil {
		tw.Close()
		zw.Close()
		return ocispec.Descriptor{}, fmt.Errorf("tar dir: %w", err)
	}

	if err := tw.Close(); err != nil {
		zw.Close()
		return ocispec.Descriptor{}, fmt.Errorf("close tar writer: %w", err)
	}

	if err := zw.Close(); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("close zstd writer: %w", err)
	}

	return ocispec.Descriptor{
		MediaType: mediaType,
		Digest:    compressedDigester.Digest(),
		Size:      counter.n,
		Annotations: map[string]string{
			ocispec.AnnotationTitle: "root.tar.zst",
		},
	}, nil
}

type countingWriter struct {
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
