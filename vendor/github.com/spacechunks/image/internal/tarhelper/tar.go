// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Yannic Bastian Rieger

package tarhelper

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// TarDir writes every file and directory under srcDir into tw. symlinks are
// resolved. their target's actual content is stored under the symlink's path. symlink
// cycles are detected and skipped.
func TarDir(tw *tar.Writer, srcDir string) error {
	visited := map[string]struct{}{}
	if resolved, err := filepath.EvalSymlinks(srcDir); err == nil {
		visited[resolved] = struct{}{}
	}

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("read dir: %w", err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	for _, e := range entries {
		if err := addTarEntry(tw, e.Name(), filepath.Join(srcDir, e.Name()), visited); err != nil {
			return fmt.Errorf("tar entry: %w", err)
		}
	}
	return nil
}

// addTarEntry stats fsPath following symlinks and writes it into tw under
// name. directories (including symlinked ones) are recursed into.
func addTarEntry(tw *tar.Writer, name, fsPath string, visited map[string]struct{}) error {
	info, err := os.Stat(fsPath)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", fsPath, err)
	}

	if info.IsDir() {
		resolved, err := filepath.EvalSymlinks(fsPath)
		if err != nil {
			return err
		}

		if _, ok := visited[resolved]; ok {
			return nil
		}

		visited[resolved] = struct{}{}

		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return fmt.Errorf("file info header: %w", err)
		}

		hdr.Name = name + "/"
		normalizeHeader(hdr, info)

		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("write header: %w", err)
		}

		entries, err := os.ReadDir(fsPath)
		if err != nil {
			return fmt.Errorf("read dir: %w", err)
		}

		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		for _, e := range entries {
			if err := addTarEntry(tw, name+"/"+e.Name(), filepath.Join(fsPath, e.Name()), visited); err != nil {
				return fmt.Errorf("add entry: %w", err)
			}
		}

		return nil
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s: unsupported file type %v", fsPath, info.Mode())
	}

	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return fmt.Errorf("file info header: %w", err)
	}

	hdr.Name = name
	normalizeHeader(hdr, info)
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write header: %w", err)
	}

	f, err := os.Open(fsPath)
	if err != nil {
		return fmt.Errorf("open file: %w", err)
	}

	defer f.Close()

	if _, err := io.Copy(tw, f); err != nil {
		return fmt.Errorf("copy: %w", err)
	}

	return nil
}

// normalizeHeader strips build-host-specific metadata, so tar output is reproducible.
// it widens permissions, so every entry is readable and writable by any user. we do
// this to not run into problems when the image needs to be mounted.
func normalizeHeader(hdr *tar.Header, info os.FileInfo) {
	hdr.ModTime = time.Unix(0, 0)
	hdr.AccessTime = time.Time{}
	hdr.ChangeTime = time.Time{}
	hdr.Uid = 0
	hdr.Gid = 0
	hdr.Uname = ""
	hdr.Gname = ""

	switch {
	case info.IsDir():
		hdr.Mode = 0o777
	case info.Mode().IsRegular():
		hdr.Mode = 0o666
	}
}
