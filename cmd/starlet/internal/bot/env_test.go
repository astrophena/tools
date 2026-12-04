// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package bot_test

import (
	"os"
	"testing"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/tools/cmd/starlet/internal/bot"
)

func TestEnvironmentDocumentation(t *testing.T) {
	t.Parallel()
	const docFile = "doc.md"

	got := bot.New(bot.Opts{}).Documentation()
	if *update {
		if err := os.WriteFile(docFile, []byte(got), 0o644); err != nil {
			t.Fatalf("failed to update file: %v", err)
		}
		return
	}

	want, err := os.ReadFile(docFile)
	if err != nil {
		t.Fatalf("failed to read file: %v", err)
	}
	testutil.AssertEqual(t, got, string(want))
}
