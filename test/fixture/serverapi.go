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

package fixture

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

const (
	FakeServerAPIAddress = "198.51.100.50"
	FakeServerAPIPort    = 30000
)

type FakeServerAPIServer struct {
	Name     string
	FlavorID string
	ImageID  string
	State    string
}

type FakeServerAPIImage struct {
	ID       string
	Name     string
	Labels   map[string]string
	State    string
	Uploaded []byte
}

type FakeServerAPI struct {
	*httptest.Server

	mu              sync.Mutex
	servers         map[string]*FakeServerAPIServer
	images          map[string]*FakeServerAPIImage
	failUploadNames map[string]struct{}
}

func NewFakeServerAPI(t *testing.T) *FakeServerAPI {
	api := &FakeServerAPI{
		servers:         make(map[string]*FakeServerAPIServer),
		images:          make(map[string]*FakeServerAPIImage),
		failUploadNames: make(map[string]struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /server/v1alpha1/minigame-servers", api.createMinigameServer)
	mux.HandleFunc("GET /server/v1alpha1/minigame-servers/{id}", api.getMinigameServer)
	mux.HandleFunc("DELETE /server/v1alpha1/minigame-servers/{id}", api.deleteMinigameServer)
	mux.HandleFunc("POST /server/v1alpha1/images", api.createImage)
	mux.HandleFunc("GET /server/v1alpha1/images", api.listImages)
	mux.HandleFunc("GET /server/v1alpha1/images/{id}", api.getImage)
	mux.HandleFunc("POST /server/v1alpha1/images/{id}/upload", api.uploadImage)

	api.Server = httptest.NewServer(mux)
	t.Cleanup(api.Close)

	return api
}

// CreateExistingImage seeds the fake server api with an image that already
// exists, so tests can assert that the image worker reuses it instead of
// creating a duplicate.
func (f *FakeServerAPI) CreateExistingImage(t *testing.T, name string) FakeServerAPIImage {
	img := &FakeServerAPIImage{
		ID:    uuid.NewString(),
		Name:  name,
		State: "created",
	}

	f.mu.Lock()
	f.images[img.ID] = img
	f.mu.Unlock()

	t.Cleanup(func() {
		f.mu.Lock()
		delete(f.images, img.ID)
		f.mu.Unlock()
	})

	return *img
}

// FailImageUpload makes any image with the given name transition to state
// "error" instead of "created" once uploaded, so tests can assert on the
// image worker's error handling.
func (f *FakeServerAPI) FailImageUpload(name string) {
	f.mu.Lock()
	f.failUploadNames[name] = struct{}{}
	f.mu.Unlock()
}

// Images returns a snapshot of the images currently known to the fake
// server api, so tests can assert on what got created.
func (f *FakeServerAPI) Images() []FakeServerAPIImage {
	f.mu.Lock()
	defer f.mu.Unlock()

	images := make([]FakeServerAPIImage, 0, len(f.images))
	for _, img := range f.images {
		images = append(images, *img)
	}

	return images
}

func (f *FakeServerAPI) createMinigameServer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		FlavorID string `json:"flavorId"`
		ImageID  string `json:"imageId"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id := uuid.NewString()

	f.mu.Lock()
	f.servers[id] = &FakeServerAPIServer{
		Name:     req.Name,
		FlavorID: req.FlavorID,
		ImageID:  req.ImageID,
		State:    "running",
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"job": map[string]any{
			"id":         uuid.NewString(),
			"resourceId": id,
			"state":      "completed",
		},
	})
}

func (f *FakeServerAPI) getMinigameServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	f.mu.Lock()
	s, ok := f.servers[id]
	f.mu.Unlock()

	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":    "not_found",
			"message": "server not found",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"minigameServer": map[string]any{
			"id":       id,
			"name":     s.Name,
			"flavorId": s.FlavorID,
			"imageId":  s.ImageID,
			"state":    s.State,
			"network": map[string]any{
				"address": FakeServerAPIAddress,
				"port":    FakeServerAPIPort,
			},
		},
	})
}

func (f *FakeServerAPI) deleteMinigameServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	f.mu.Lock()
	delete(f.servers, id)
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"job": map[string]any{
			"id":         uuid.NewString(),
			"resourceId": id,
			"state":      "completed",
		},
	})
}

func (f *FakeServerAPI) createImage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	img := &FakeServerAPIImage{
		ID:     uuid.NewString(),
		Name:   req.Name,
		Labels: req.Labels,
		State:  "upload_pending",
	}

	f.mu.Lock()
	f.images[img.ID] = img
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"image": fakeImageToAPI(img),
	})
}

func (f *FakeServerAPI) listImages(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	images := make([]map[string]any, 0, len(f.images))
	for _, img := range f.images {
		images = append(images, fakeImageToAPI(img))
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"images": images,
	})
}

func (f *FakeServerAPI) getImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	f.mu.Lock()
	img, ok := f.images[id]
	f.mu.Unlock()

	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":    "not_found",
			"message": "image not found",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"image": fakeImageToAPI(img),
	})
}

func (f *FakeServerAPI) uploadImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	f.mu.Lock()
	img, ok := f.images[id]
	f.mu.Unlock()

	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":    "not_found",
			"message": "image not found",
		})
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	content, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	f.mu.Lock()
	img.Uploaded = content
	if _, shouldFail := f.failUploadNames[img.Name]; shouldFail {
		img.State = "error"
	} else {
		img.State = "created"
	}
	f.mu.Unlock()

	w.WriteHeader(http.StatusCreated)
}

func fakeImageToAPI(img *FakeServerAPIImage) map[string]any {
	now := time.Now().Format(time.RFC3339)
	return map[string]any{
		"id":        img.ID,
		"name":      img.Name,
		"labels":    img.Labels,
		"state":     img.State,
		"createdAt": now,
		"updatedAt": now,
	}
}
