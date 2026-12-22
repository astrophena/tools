// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package ssh implements the Starlark ssh module.
package ssh

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	xssh "golang.org/x/crypto/ssh"
)

// Module returns the Starlark ssh module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "ssh",
		Members: starlark.StringDict{
			"key": boot.TaskBuiltin("ssh.key", m.key),
		},
	}
}

type module struct {
	rt *boot.Runtime
}

func (m *module) key(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		path       string
		keyType    = "ed25519"
		comment    string
		passphrase string
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"path", &path,
		"type?", &keyType,
		"comment?", &comment,
		"passphrase?", &passphrase,
	); err != nil {
		return nil, err
	}
	switch keyType {
	case "ed25519", "ecdsa", "rsa":
	default:
		return nil, fmt.Errorf("%s: unsupported key type %q", b.Name(), keyType)
	}
	if comment == "" {
		hostname, err := m.rt.Hostname()
		if err != nil {
			return nil, err
		}
		comment = hostname
	}
	abs := m.rt.ResolveTarget(path)

	boot.AddAction(thread, boot.Action{
		Title:   "ssh-keygen " + filepath.Base(abs),
		Summary: fmt.Sprintf("ssh-keygen %s %s", keyType, abs),
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			if _, err := os.Stat(abs); err == nil {
				return boot.ResultSkip, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := generateKeyPair(abs, keyType, comment, passphrase); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func generateKeyPair(abs, keyType, comment, passphrase string) error {
	var (
		priv crypto.PrivateKey
		pub  crypto.PublicKey
		err  error
	)
	switch keyType {
	case "ed25519":
		pub, priv, err = ed25519.GenerateKey(rand.Reader)
	case "ecdsa":
		var key *ecdsa.PrivateKey
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err == nil {
			priv, pub = key, &key.PublicKey
		}
	case "rsa":
		var key *rsa.PrivateKey
		key, err = rsa.GenerateKey(rand.Reader, 4096)
		if err == nil {
			priv, pub = key, &key.PublicKey
		}
	default:
		return fmt.Errorf("unsupported key type %q", keyType)
	}
	if err != nil {
		return err
	}

	var block *pem.Block
	if passphrase == "" {
		block, err = xssh.MarshalPrivateKey(priv, comment)
	} else {
		block, err = xssh.MarshalPrivateKeyWithPassphrase(priv, comment, []byte(passphrase))
	}
	if err != nil {
		return err
	}
	privData := pem.EncodeToMemory(block)

	sshPub, err := xssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	pubLine := strings.TrimRight(string(xssh.MarshalAuthorizedKey(sshPub)), "\n")
	if comment != "" {
		pubLine += " " + comment
	}
	pubData := []byte(pubLine + "\n")

	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return err
	}
	if err := boot.WriteFileAtomic(abs, privData, 0o600); err != nil {
		return err
	}
	if err := boot.WriteFileAtomic(abs+".pub", pubData, 0o644); err != nil {
		os.Remove(abs)
		return err
	}
	return nil
}
