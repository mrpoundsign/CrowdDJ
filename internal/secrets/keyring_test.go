package secrets

import (
	"errors"
	"testing"
)

type mockKeyringProvider struct {
	data map[string]string
}

func (m *mockKeyringProvider) Set(service, user, password string) error {
	m.data[service+":"+user] = password
	return nil
}

func (m *mockKeyringProvider) Get(service, user string) (string, error) {
	v, ok := m.data[service+":"+user]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *mockKeyringProvider) Delete(service, user string) error {
	delete(m.data, service+":"+user)
	return nil
}

func TestKeyringStore(t *testing.T) {
	prov := &mockKeyringProvider{data: make(map[string]string)}
	store := newKeyringStoreWithProvider("CrowdDJTest", prov)

	if err := store.Set("test_token", "secret123"); err != nil {
		t.Fatalf("unexpected error setting secret: %v", err)
	}

	val, err := store.Get("test_token")
	if err != nil || val != "secret123" {
		t.Fatalf("expected secret123, got %q, err=%v", val, err)
	}

	if err := store.Delete("test_token"); err != nil {
		t.Fatalf("unexpected error deleting secret: %v", err)
	}

	_, err = store.Get("test_token")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
