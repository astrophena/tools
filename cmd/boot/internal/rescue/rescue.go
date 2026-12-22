// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package rescue implements the Starlark rescue module.
package rescue

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark rescue module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "rescue",
		Members: starlark.StringDict{
			"update": boot.TaskBuiltin("rescue.update", m.update),
		},
	}
}

type module struct {
	rt *boot.Runtime
}

func (m *module) update(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		source string
		espDir = "/efi/EFI/Linux"
		keep   = 3
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"source", &source,
		"esp_dir?", &espDir,
		"keep?", &keep,
	); err != nil {
		return nil, err
	}
	src := m.rt.ResolveSource(source)
	esp := m.rt.ResolveTarget(espDir)

	summary := fmt.Sprintf("update rescue image from %s to %s (keep %d)", src, esp, keep)
	currentSummary := summary
	var summaryMu sync.Mutex
	setSummary := func(next string) {
		summaryMu.Lock()
		currentSummary = next
		summaryMu.Unlock()
	}

	boot.AddAction(thread, boot.Action{
		Title:   "update rescue image",
		Summary: summary,
		Describe: func() string {
			summaryMu.Lock()
			defer summaryMu.Unlock()
			return currentSummary
		},
		RequiresSudo: m.rt.NeedsSudo(),
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			if _, err := os.Stat(src); err != nil {
				return "", err
			}
			if _, err := os.Stat(esp); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					setSummary(fmt.Sprintf("%s: ESP directory does not exist", summary))
					return boot.ResultSkip, nil
				}
				return "", err
			}
			images, err := rescueImages(esp)
			if err != nil {
				return "", err
			}
			now := time.Now()
			if len(images) > 0 && sameMonth(images[0].modTime, now) {
				setSummary(fmt.Sprintf("%s: latest installed image %s is from %s", summary, filepath.Base(images[0].path), monthName(images[0].modTime)))
				return boot.ResultSkip, nil
			}
			setSummary(rescuePlanSummary(summary, images, now))
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := boot.RunCommand(ctx, src, "mkosi", "build"); err != nil {
				return "", err
			}
			outputDir := filepath.Join(src, "mkosi.output")
			builtImages, err := rescueImages(outputDir)
			if err != nil {
				return "", err
			}
			if len(builtImages) == 0 {
				return "", fmt.Errorf("no built rescue image found in %s", outputDir)
			}
			built := builtImages[0].path
			target := filepath.Join(esp, filepath.Base(built))
			if err := runSudo(ctx, m.rt, "cp", "--", built, target); err != nil {
				return "", err
			}
			if err := runSudo(ctx, m.rt, "sbctl", "sign", "-s", "--", target); err != nil {
				cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				_ = runSudo(cleanCtx, m.rt, "rm", "-f", "--", target)
				cancel()
				return "", err
			}
			if err := prune(ctx, m.rt, esp, keep); err != nil {
				return "", err
			}
			if err := pruneOutput(ctx, m.rt, outputDir, keep); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

type image struct {
	path    string
	modTime time.Time
}

func rescueImages(dir string) ([]image, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var images []image
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "arch-linux-rescue_") || !strings.HasSuffix(entry.Name(), ".efi") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		images = append(images, image{
			path:    filepath.Join(dir, entry.Name()),
			modTime: info.ModTime(),
		})
	}
	slices.SortFunc(images, func(a, b image) int { return b.modTime.Compare(a.modTime) })
	return images, nil
}

func sameMonth(a, b time.Time) bool { return a.Year() == b.Year() && a.Month() == b.Month() }

func rescuePlanSummary(summary string, images []image, now time.Time) string {
	if len(images) == 0 {
		return fmt.Sprintf("%s: would build and install initial %s image", summary, monthName(now))
	}
	return fmt.Sprintf(
		"%s: would build and install %s image; latest installed image is %s from %s",
		summary,
		monthName(now),
		filepath.Base(images[0].path),
		monthName(images[0].modTime),
	)
}

func monthName(t time.Time) string { return t.Format("January 2006") }

func prune(ctx context.Context, rt *boot.Runtime, esp string, keep int) error {
	if keep <= 0 {
		return nil
	}
	images, err := rescueImages(esp)
	if err != nil {
		return err
	}
	if len(images) <= keep {
		return nil
	}
	for _, img := range images[keep:] {
		if err := runSudo(ctx, rt, "rm", "-f", "--", img.path); err != nil {
			return err
		}
		_ = runSudo(ctx, rt, "sbctl", "remove-file", "--", img.path)
	}
	return nil
}

type outputBuild struct {
	stamp string
	paths []string
}

func rescueOutputStamp(name string) (string, bool) {
	const prefix = "arch-linux-rescue_"
	_, rest, ok := strings.Cut(name, prefix)
	if !ok || len(rest) < 12 {
		return "", false
	}
	stamp := rest[:12]
	for i := range stamp {
		if stamp[i] < '0' || stamp[i] > '9' {
			return "", false
		}
	}
	return stamp, true
}

func rescueOutputBuilds(dir string) ([]outputBuild, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	builds := make(map[string][]string)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		stamp, ok := rescueOutputStamp(entry.Name())
		if !ok {
			continue
		}
		builds[stamp] = append(builds[stamp], filepath.Join(dir, entry.Name()))
	}
	out := make([]outputBuild, 0, len(builds))
	for stamp, paths := range builds {
		slices.Sort(paths)
		out = append(out, outputBuild{
			stamp: stamp,
			paths: paths,
		})
	}
	slices.SortFunc(out, func(a, b outputBuild) int { return strings.Compare(b.stamp, a.stamp) })
	return out, nil
}

func pruneOutput(ctx context.Context, rt *boot.Runtime, dir string, keep int) error {
	if keep <= 0 {
		return nil
	}
	builds, err := rescueOutputBuilds(dir)
	if err != nil {
		return err
	}
	if len(builds) <= keep {
		return nil
	}
	for _, build := range builds[keep:] {
		for _, path := range build.paths {
			if err := runSudo(ctx, rt, "rm", "-f", "--", path); err != nil {
				return err
			}
		}
	}
	return nil
}

func runSudo(ctx context.Context, rt *boot.Runtime, argv ...string) error {
	return boot.RunCommand(ctx, "", rt.SudoArgv(argv...)...)
}
