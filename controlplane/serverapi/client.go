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

// Package serverapi is a client for the server api (see
// api/server/v1alpha1/spec/openapi.bundled.yaml in the control-plane repo),
// which manages flavors (compute sizing), images (uploaded OCI artifacts)
// and minigame servers built from those.
package serverapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var (
	ErrServerNotFound = errors.New("server not found")
	ErrFlavorNotFound = errors.New("flavor not found")
	ErrImageNotFound  = errors.New("image not found")
)

type Client interface {
	ListFlavors(ctx context.Context) ([]Flavor, error)
	GetFlavor(ctx context.Context, id string) (Flavor, error)

	ListMinigameServers(ctx context.Context) ([]MinigameServer, error)
	CreateMinigameServer(
		ctx context.Context,
		name string,
		flavorID string,
		imageID string,
		labels map[string]string,
	) (string, error)
	GetMinigameServer(ctx context.Context, id string) (MinigameServer, error)
	DeleteMinigameServer(ctx context.Context, id string) error

	CreateImage(ctx context.Context, name string, labels map[string]string) (Image, error)
	ListImages(ctx context.Context) ([]Image, error)
	GetImage(ctx context.Context, id string) (Image, error)
	DeleteImage(ctx context.Context, id string) (Image, error)
	UploadImage(ctx context.Context, id string, filename string, content io.Reader) error
}

type httpClient struct {
	baseURL string
	http    *http.Client
}

func NewClient(baseURL string) Client {
	return &httpClient{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		http:    &http.Client{},
	}
}

type apiError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type apiJob struct {
	ResourceId string `json:"resourceId"`
}

type jobCreateResponse struct {
	Job apiJob `json:"job"`
}

func (c *httpClient) do(ctx context.Context, method string, path string, body any, out any) (int, error) {
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("marshal request body: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}

	return c.doRaw(ctx, method, path, "application/json", reqBody, out)
}

func (c *httpClient) doRaw(
	ctx context.Context,
	method string,
	path string,
	contentType string,
	body io.Reader,
	out any,
) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, fmt.Errorf("new request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		var apiErr apiError
		if err := json.NewDecoder(resp.Body).Decode(&apiErr); err != nil {
			return resp.StatusCode, fmt.Errorf("unexpected status code %d", resp.StatusCode)
		}
		return resp.StatusCode, fmt.Errorf(
			"unexpected status code %d: %s (%s)",
			resp.StatusCode,
			apiErr.Message,
			apiErr.Type,
		)
	}

	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode response: %w", err)
		}
	}

	return resp.StatusCode, nil
}
