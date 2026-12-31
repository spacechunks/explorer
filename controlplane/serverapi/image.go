/*
 Explorer Platform, a platform for hosting and discovering Minecraft servers.
 Copyright (C) 2024 Yannic Rieger <oss@76k.io>

 This program is free software: you can redistribute it and/or modify
 it under the terms of the GNU Affero General Public License as published by
 the Free Software Foundation, either version 3 of the License, or
 (at your option) any later version.

 This program is distributed in the hope that it will be useful,
 but WITHOUT ANY WARRANTY; without even the implied warranty of
 MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 GNU Affero General Public License for more details.

 You should have received a copy of the GNU Affero General Public License
 along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package serverapi

import (
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
)

type ImageState string

const (
	ImageStateUploadPending ImageState = "upload_pending"
	ImageStateCreated       ImageState = "created"
	ImageStateError         ImageState = "error"
)

type Image struct {
	ID        string
	Name      string
	Labels    map[string]string
	State     ImageState
	CreatedAt string
	UpdatedAt string
}

type apiImage struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Labels    map[string]string `json:"labels"`
	State     ImageState        `json:"state"`
	CreatedAt string            `json:"createdAt"`
	UpdatedAt string            `json:"updatedAt"`
}

func (i apiImage) toImage() Image {
	return Image{
		ID:        i.ID,
		Name:      i.Name,
		Labels:    i.Labels,
		State:     i.State,
		CreatedAt: i.CreatedAt,
		UpdatedAt: i.UpdatedAt,
	}
}

type listImagesResponse struct {
	Images []apiImage `json:"images"`
}

type createImageRequest struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels,omitempty"`
}

type createImageResponse struct {
	Image apiImage `json:"image"`
}

type getImageResponse struct {
	Image apiImage `json:"image"`
}

func (c *httpClient) CreateImage(ctx context.Context, name string, labels map[string]string) (Image, error) {
	var resp createImageResponse
	if _, err := c.do(ctx, http.MethodPost, "/server/v1alpha1/images", createImageRequest{
		Name:   name,
		Labels: labels,
	}, &resp); err != nil {
		return Image{}, err
	}

	return resp.Image.toImage(), nil
}

func (c *httpClient) ListImages(ctx context.Context) ([]Image, error) {
	var resp listImagesResponse
	if _, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/images", nil, &resp); err != nil {
		return nil, err
	}

	images := make([]Image, 0, len(resp.Images))
	for _, img := range resp.Images {
		images = append(images, img.toImage())
	}

	return images, nil
}

func (c *httpClient) GetImage(ctx context.Context, id string) (Image, error) {
	var resp getImageResponse
	if statusCode, err := c.do(ctx, http.MethodGet, "/server/v1alpha1/images/"+id, nil, &resp); err != nil {
		if statusCode == http.StatusNotFound {
			return Image{}, ErrImageNotFound
		}
		return Image{}, err
	}

	return resp.Image.toImage(), nil
}

func (c *httpClient) DeleteImage(ctx context.Context, id string) (Image, error) {
	var resp apiImage
	if statusCode, err := c.do(ctx, http.MethodDelete, "/server/v1alpha1/images/"+id, nil, &resp); err != nil {
		if statusCode == http.StatusNotFound {
			return Image{}, ErrImageNotFound
		}
		return Image{}, err
	}

	return resp.toImage(), nil
}

func (c *httpClient) UploadImage(ctx context.Context, id string, filename string, content io.Reader) error {
	r, w := io.Pipe()
	mw := multipart.NewWriter(w)

	go func() {
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			_ = w.CloseWithError(fmt.Errorf("create form file: %w", err))
			return
		}

		if _, err := io.Copy(part, content); err != nil {
			_ = w.CloseWithError(fmt.Errorf("copy file content: %w", err))
			return
		}

		if err := mw.Close(); err != nil {
			_ = w.CloseWithError(fmt.Errorf("close multipart writer: %w", err))
			return
		}

		_ = w.Close()
	}()

	statusCode, err := c.doRaw(
		ctx,
		http.MethodPost,
		"/server/v1alpha1/images/"+id+"/upload",
		mw.FormDataContentType(),
		r,
		nil,
	)
	if err != nil {
		if statusCode == http.StatusNotFound {
			return ErrImageNotFound
		}
		return err
	}

	return nil
}
