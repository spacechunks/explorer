// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Yannic Bastian Rieger

package v1

const (
	ArtifactType            = "application/vnd.chunks.cloud.image.v1"
	RootLayerMediaTypeZstd  = "application/vnd.chunks.cloud.root.v1.tar+zstd"
	ManifestConfigMediaType = "application/vnd.chunks.cloud.image.config.v1+json"
	ConfigLayerMediaType    = "application/vnd.chunks.cloud.image.config.v1+json"
)

type Config struct {
	// Platform specifies the type of software platform found in the root.
	// Values put here should be in snake_case. This property is required.
	Platform string `json:"platform"`

	// CMD contains instructions on how to run the software platform found in the root. This property is required.
	CMD []string `json:"cmd"`

	// Version of the software platform found in the root.
	Version string `json:"version,omitempty"`

	// Created is the RFC 3339 formatted date when the image was created.
	Created string `json:"created,omitempty"`

	// CreatedBy specifies the tool that was used to generate this image.
	CreatedBy string `json:"createdBy,omitempty"`

	// Labels contain arbitrary metadata.
	Labels map[string]any `json:"labels,omitempty"`
}
