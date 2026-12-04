package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// memoryProvider is an in-memory StorageProvider for probe tests.
type memoryProvider struct {
	objects      map[string][]byte
	failUpload   error
	failDownload error
	failDelete   error
	hideAfterPut bool
}

func newMemoryProvider() *memoryProvider {
	return &memoryProvider{objects: map[string][]byte{}}
}

func (m *memoryProvider) Name() string { return "memory" }

func (m *memoryProvider) Upload(_ context.Context, key string, reader io.Reader) error {
	if m.failUpload != nil {
		return m.failUpload
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	m.objects[key] = data
	return nil
}

func (m *memoryProvider) Download(_ context.Context, key string) (io.ReadCloser, error) {
	if m.failDownload != nil {
		return nil, m.failDownload
	}
	data, ok := m.objects[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *memoryProvider) Delete(_ context.Context, key string) error {
	if m.failDelete != nil {
		return m.failDelete
	}
	delete(m.objects, key)
	return nil
}

func (m *memoryProvider) Exists(_ context.Context, key string) (bool, error) {
	if m.hideAfterPut {
		return false, nil
	}
	_, ok := m.objects[key]
	return ok, nil
}

func (m *memoryProvider) List(context.Context, string) ([]string, error) { return nil, nil }

func TestProbeSucceedsAndCleansUp(t *testing.T) {
	provider := newMemoryProvider()
	if err := Probe(context.Background(), provider); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if len(provider.objects) != 0 {
		t.Fatalf("probe left %d objects behind", len(provider.objects))
	}
}

func TestProbeReportsFailingStep(t *testing.T) {
	cases := map[string]struct {
		configure func(*memoryProvider)
		want      string
	}{
		"upload":   {func(m *memoryProvider) { m.failUpload = errors.New("denied") }, "write test object"},
		"visible":  {func(m *memoryProvider) { m.hideAfterPut = true }, "not visible"},
		"download": {func(m *memoryProvider) { m.failDownload = errors.New("io") }, "read test object"},
		"delete":   {func(m *memoryProvider) { m.failDelete = errors.New("locked") }, "delete test object"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			provider := newMemoryProvider()
			tc.configure(provider)
			err := Probe(context.Background(), provider)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Probe error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}
