// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Yannic Bastian Rieger

package v1

import "github.com/klauspost/compress/zstd"

type createOpts struct {
	Tag                  string
	ZstdCompressionLevel zstd.EncoderLevel
}

type CreateOption func(opts *createOpts)

func WithZstdCompressionLevel(lvl zstd.EncoderLevel) CreateOption {
	return func(opts *createOpts) {
		opts.ZstdCompressionLevel = lvl
	}
}

func WithTag(tag string) CreateOption {
	return func(opts *createOpts) {
		opts.Tag = tag
	}
}

var defaultOpts = createOpts{
	Tag:                  "latest",
	ZstdCompressionLevel: zstd.SpeedDefault,
}
