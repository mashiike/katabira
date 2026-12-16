package katabira

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	storage "google.golang.org/api/storage/v1"
)

// gcsRunStore keeps run records in Cloud Storage with Application Default
// Credentials. When STORAGE_EMULATOR_HOST is set, as for the Cloud Storage
// client libraries, it talks to that emulator without credentials.
type gcsRunStore struct {
	loc     runStoreLocation
	objects *storage.ObjectsService
}

func openGCSRunStore(ctx context.Context, loc runStoreLocation) (runStore, error) {
	var options []option.ClientOption
	if host := os.Getenv("STORAGE_EMULATOR_HOST"); host != "" {
		if !strings.Contains(host, "://") {
			host = "http://" + host
		}
		options = append(options, option.WithEndpoint(strings.TrimSuffix(host, "/")+"/storage/v1/"), option.WithoutAuthentication())
	}
	service, err := storage.NewService(ctx, options...)
	if err != nil {
		return nil, err
	}
	return &gcsRunStore{loc: loc, objects: storage.NewObjectsService(service)}, nil
}

func (s *gcsRunStore) String() string { return s.loc.uri }

func (s *gcsRunStore) put(ctx context.Context, runID, name string, data []byte) error {
	_, err := s.objects.Insert(s.loc.bucket, &storage.Object{Name: s.loc.key(runID, name)}).
		Media(bytes.NewReader(data)).Context(ctx).Do()
	return err
}

func (s *gcsRunStore) get(ctx context.Context, runID, name string) ([]byte, error) {
	resp, err := s.objects.Get(s.loc.bucket, s.loc.key(runID, name)).Context(ctx).Download()
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound {
		return nil, errRecordNotExist(s, runID, name)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return io.ReadAll(resp.Body)
}

func (s *gcsRunStore) list(ctx context.Context, runID string) ([]string, error) {
	prefix := s.loc.key(runID, "")
	var names []string
	err := s.objects.List(s.loc.bucket).Prefix(prefix).Fields("nextPageToken", "items/name").Pages(ctx, func(page *storage.Objects) error {
		for _, object := range page.Items {
			if name := strings.TrimPrefix(object.Name, prefix); name != "" && !strings.HasSuffix(name, "/") {
				names = append(names, name)
			}
		}
		return nil
	})
	return names, err
}
