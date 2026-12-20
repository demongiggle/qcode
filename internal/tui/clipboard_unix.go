//go:build unix && !darwin

package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"qcode/internal/llm"
)

func unixClipboardImage(ctx context.Context) (llm.Image, error) {
	waylandDisplay := os.Getenv("WAYLAND_DISPLAY")
	x11Display := os.Getenv("DISPLAY")
	wsl := isWSL()

	var sawNoImage bool
	var lastErr error

	// 1. Native Wayland data-control, then wl-paste fallback.
	if waylandDisplay != "" {
		img, err := waylandClipboardImage(ctx, waylandDisplay)
		if err == nil {
			return img, nil
		}
		if errors.Is(err, errNoClipboardImage) {
			if !wsl {
				return llm.Image{}, errNoClipboardImage
			}
			sawNoImage = true
		} else {
			lastErr = err
			img, err = wlPasteClipboardImage(ctx)
			if err == nil {
				return img, nil
			}
			if errors.Is(err, errNoClipboardImage) {
				if !wsl {
					return llm.Image{}, errNoClipboardImage
				}
				sawNoImage = true
			} else if !errors.Is(err, exec.ErrNotFound) {
				lastErr = err
			}
		}
	}

	// 2. Native X11 (also XWayland fallback on compositors without data-control),
	//    then xclip fallback.
	if x11Display != "" {
		img, err := x11ClipboardImage(ctx, x11Display)
		if err == nil {
			return img, nil
		}
		if errors.Is(err, errNoClipboardImage) {
			if !wsl {
				return llm.Image{}, errNoClipboardImage
			}
			sawNoImage = true
		} else {
			lastErr = err
			img, err = xclipClipboardImage(ctx)
			if err == nil {
				return img, nil
			}
			if errors.Is(err, errNoClipboardImage) {
				if !wsl {
					return llm.Image{}, errNoClipboardImage
				}
				sawNoImage = true
			} else if !errors.Is(err, exec.ErrNotFound) {
				lastErr = err
			}
		}
	}

	// 3. WSL fallback to the Windows host clipboard via powershell.exe.
	if wsl {
		img, err := windowsClipboardImage(ctx)
		if err == nil {
			return img, nil
		}
		if errors.Is(err, errNoClipboardImage) {
			sawNoImage = true
		} else if !errors.Is(err, exec.ErrNotFound) {
			lastErr = err
		}
	}

	if sawNoImage {
		return llm.Image{}, errNoClipboardImage
	}
	if lastErr != nil {
		return llm.Image{}, fmt.Errorf("%w (try /paste <path>)", lastErr)
	}
	return llm.Image{}, errors.New("no clipboard display available (try /paste <path>)")
}

func wlPasteClipboardImage(ctx context.Context) (llm.Image, error) {
	img, stderr, err := readImageFromCommand(ctx, "wl-paste", "--no-newline", "--type", "image")
	if err == nil {
		return img, nil
	}
	if errors.Is(err, errNoClipboardImage) && isClipboardBackendError(stderr) {
		return llm.Image{}, errors.New(strings.TrimSpace(stderr))
	}
	return llm.Image{}, err
}

func xclipClipboardImage(ctx context.Context) (llm.Image, error) {
	target := "image/png"
	targetsCmd := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-out", "-target", "TARGETS")
	var outBuf, errBuf bytes.Buffer
	targetsCmd.Stdout = &outBuf
	targetsCmd.Stderr = &errBuf
	if err := targetsCmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return llm.Image{}, err
		}
		if isClipboardBackendError(errBuf.String()) {
			return llm.Image{}, errors.New(strings.TrimSpace(errBuf.String()))
		}
	} else if targetsText, ok := printableText(outBuf.Bytes()); ok {
		var mimes []string
		for _, line := range strings.Split(targetsText, "\n") {
			if m := strings.TrimSpace(line); m != "" {
				mimes = append(mimes, m)
			}
		}
		if len(mimes) > 0 {
			chosen := selectImageMIME(mimes)
			if chosen == "" {
				return llm.Image{}, errNoClipboardImage
			}
			target = chosen
		}
	}

	img, stderr, err := readImageFromCommand(ctx, "xclip", "-selection", "clipboard", "-out", "-target", target)
	if err == nil {
		return img, nil
	}
	if errors.Is(err, errNoClipboardImage) && isClipboardBackendError(stderr) {
		return llm.Image{}, errors.New(strings.TrimSpace(stderr))
	}
	return llm.Image{}, err
}

func printableText(b []byte) (string, bool) {
	if len(b) == 0 {
		return "", false
	}
	for _, c := range b {
		if c == 0 || (c < 0x20 && c != '\n' && c != '\r' && c != '\t') || c >= 0x7f {
			return "", false
		}
	}
	return string(b), true
}

func isClipboardBackendError(stderr string) bool {
	lower := strings.ToLower(strings.TrimSpace(stderr))
	if lower == "" {
		return false
	}
	for _, marker := range []string{
		"failed to connect",
		"can't open display",
		"cannot open display",
		"doesn't support",
		"does not support",
		"not set",
		"no such file",
		"connection refused",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isWSL() bool {
	if os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != "" {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(data))
	return strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
}
