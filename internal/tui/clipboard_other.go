//go:build !unix || darwin

package tui

import (
	"context"
	"errors"

	"qcode/internal/llm"
)

func unixClipboardImage(context.Context) (llm.Image, error) {
	return llm.Image{}, errors.New("clipboard image paste is not supported on this platform")
}
