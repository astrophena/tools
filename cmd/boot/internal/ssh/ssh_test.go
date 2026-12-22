// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package ssh

import (
	"os"
	"path/filepath"
	"testing"

	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/testutil"

	"go.starlark.net/starlark"
)

func TestSSHKeySkipsExistingKey(t *testing.T) {
	root := t.TempDir()
	keyPath := filepath.Join(root, "key")
	if err := os.WriteFile(keyPath, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := &boot.Runtime{
		Root: root,
	}
	h := testutil.NewTask(t, "test")
	m := &module{
		rt: rt,
	}
	action := h.EmitOne("ssh.key", m.key, nil, []starlark.Tuple{
		{starlark.String("path"), starlark.String(keyPath)},
	})
	res, err := action.Apply(t.Context(), false)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if res != boot.ResultSkip {
		t.Errorf("got result %v, want %v", res, boot.ResultSkip)
	}
}

func TestSSHKeyGeneratesPair(t *testing.T) {
	root := t.TempDir()
	keyPath := filepath.Join(root, "ssh", "id_ed25519")
	m := &module{rt: &boot.Runtime{Root: root}}
	h := testutil.NewTask(t, "test")
	action := h.EmitOne("ssh.key", m.key, nil, []starlark.Tuple{
		{starlark.String("path"), starlark.String(keyPath)},
		{starlark.String("comment"), starlark.String("test@host")},
		{starlark.String("passphrase"), starlark.String("s3cr3t")},
	})
	res, err := action.Apply(t.Context(), false)
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if res != boot.ResultChange {
		t.Fatalf("got result %v, want %v", res, boot.ResultChange)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("private key mode = %o, want 600", info.Mode().Perm())
	}
	pub, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if len(pub) == 0 {
		t.Fatal("public key is empty")
	}
}
