// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package cache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestMemStore(t *testing.T) {
	t.Parallel()
	testStore(t, NewMem(t.Context(), time.Hour))
}

func TestMemTTL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const ttl = 100 * time.Millisecond
		m := NewMem(t.Context(), ttl)
		want := []byte("value")

		if err := m.Set("k", want); err != nil {
			t.Fatal(err)
		}

		// Reading refreshes expiration so the key survives past the initial TTL.
		time.Sleep(ttl / 2)
		got, err := m.Get("k")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Get before expiry = %q, want %q", got, want)
		}

		time.Sleep(ttl / 2)
		got, err = m.Get("k")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Get after refresh = %q, want %q", got, want)
		}

		time.Sleep(ttl + 20*time.Millisecond)
		got, err = m.Get("k")
		if err != nil {
			t.Fatal(err)
		}
		if got != nil {
			t.Fatalf("Get after expiry = %q, want nil", got)
		}
	})
}

func TestJSONFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "store.json")
	s, err := NewJSONFile(t.Context(), path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	testStore(t, s)

	if err := s.Set("nil", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("nil"); err != nil {
		t.Fatal(err)
	}
	stats := s.Stats()
	if stats.Expired != 0 {
		t.Errorf("expired entries = %d, want 0", stats.Expired)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewJSONFile(t.Context(), path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Stats().TotalGets; got != stats.Gets {
		t.Errorf("gets after reopening = %d, want %d", got, stats.Gets)
	}
	got, err := reopened.Get("key2")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "123" {
		t.Errorf("reopened value = %q, want %q", got, "123")
	}
}

func TestJSONFileCorruptMetrics(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"incomplete": `{"gets":2,`,
		"wrong_type": `{"gets":2,"sets":"bad"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cache.json")
			if err := os.WriteFile(path+".metrics.json", []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := NewJSONFile(t.Context(), path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Stats().TotalGets; got != 0 {
				t.Errorf("gets after corrupt metrics = %d, want 0", got)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func testStore(t *testing.T, s Store) {
	t.Helper()

	value1 := []byte(`"value1"`)
	value2 := []byte(`123`)

	if err := s.Set("key1", value1); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("key2", value2); err != nil {
		t.Fatal(err)
	}

	v, err := s.Get("key1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(v, value1) {
		t.Errorf("got %q, want %q", v, value1)
	}

	v, err = s.Get("key2")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(v, value2) {
		t.Errorf("got %q, want %q", v, value2)
	}

	v, err = s.Get("key3")
	if err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Errorf("got %q, want nil", v)
	}
}
