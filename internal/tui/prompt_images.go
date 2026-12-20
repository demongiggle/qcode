package tui

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"qcode/internal/llm"
)

// Keep binary attachments separate from editable text, history and remote drafts.
func (c *InputController) draftImages(id string) []llm.Image {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.images[id]
}

func (c *InputController) clearImages(id string) {
	c.stateMu.Lock()
	delete(c.images, id)
	c.stateMu.Unlock()
}

func (c *InputController) removeImage(id string) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	images := c.images[id]
	if len(images) == 0 {
		return false
	}
	images[len(images)-1] = llm.Image{}
	c.images[id] = images[:len(images)-1]
	return true
}

func (c *InputController) attachImage(host inputHost, path string) {
	id := host.ActiveAgentID()
	var image llm.Image
	var err error
	if path == "" {
		image, err = clipboardImage()
	} else {
		image, err = fileImage(host.WorkingDirectory(), path)
	}
	if err != nil {
		host.PrintSystemMessage("Could not attach image: " + err.Error())
		return
	}
	c.stateMu.Lock()
	if c.images == nil {
		c.images = make(map[string][]llm.Image)
	}
	c.images[id] = append(c.images[id], image)
	c.stateMu.Unlock()
	host.RepaintActive()
}

func imagePath(text string) string {
	path := strings.TrimSpace(text)
	if len(path) >= 2 && (path[0] == '"' || path[0] == '\'') && path[0] == path[len(path)-1] {
		path = path[1 : len(path)-1]
	} else if runtime.GOOS != "windows" {
		path = strings.ReplaceAll(path, "\\ ", " ")
	}
	return path
}

// Terminals typically insert a quoted or escaped path on drop. Stage it on
// Enter so the user can review the attachment before sending it.
func droppedImagePath(line, root string) bool {
	if strings.ContainsAny(line, "\r\n\x00") {
		return false
	}
	path := imagePath(line)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	return false
}

func fileImage(root, path string) (llm.Image, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return llm.Image{}, err
	}
	if !info.Mode().IsRegular() {
		return llm.Image{}, errors.New("expected a regular image file")
	}
	file, err := os.Open(path)
	if err != nil {
		return llm.Image{}, err
	}
	defer file.Close()
	return llm.ReadImage(file)
}

var (
	errNoClipboardImage = errors.New("copy an image first or use /paste <path>")
	supportedImageMIMEs = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}
)

func selectImageMIME(mimes []string) string {
	available := make(map[string]string, len(mimes))
	for _, raw := range mimes {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		base := strings.ToLower(trimmed)
		if semi := strings.IndexByte(base, ';'); semi >= 0 {
			base = strings.TrimSpace(base[:semi])
		}
		if base == "image/jpg" {
			if _, ok := available["image/jpeg"]; !ok {
				available["image/jpeg"] = trimmed
			}
			continue
		}
		if _, ok := available[base]; !ok {
			available[base] = trimmed
		}
	}
	for _, want := range supportedImageMIMEs {
		if actual, ok := available[want]; ok {
			return actual
		}
	}
	return ""
}

func clipboardImage() (llm.Image, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "windows":
		img, err := windowsClipboardImage(ctx)
		if err != nil && !errors.Is(err, errNoClipboardImage) && errors.Is(err, exec.ErrNotFound) {
			return llm.Image{}, fmt.Errorf("%w (try /paste <path>)", err)
		}
		return img, err
	case "darwin":
		return darwinClipboardImage(ctx)
	default:
		return unixClipboardImage(ctx)
	}
}

func windowsClipboardImage(ctx context.Context) (llm.Image, error) {
	img, _, err := readImageFromCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command",
		`Add-Type -AssemblyName System.Windows.Forms
$img = [System.Windows.Forms.Clipboard]::GetImage()
if (!$img) { exit 1 }
$buffer = New-Object System.IO.MemoryStream
$img.Save($buffer, [System.Drawing.Imaging.ImageFormat]::Png)
$buffer.WriteTo([Console]::OpenStandardOutput())`)
	return img, err
}

func darwinClipboardImage(ctx context.Context) (llm.Image, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", "get the clipboard as «class PNGf»")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return llm.Image{}, err
	}
	if err = cmd.Start(); err != nil {
		return llm.Image{}, fmt.Errorf("%w (try /paste <path>)", err)
	}
	// osascript prints PNG data as «data PNGf<hex>».
	header := make([]byte, len("«data PNGf"))
	if _, err = io.ReadFull(out, header); err != nil || string(header) != "«data PNGf" {
		cancel()
		_ = cmd.Wait()
		return llm.Image{}, errors.New("copy an image first")
	}
	encoded, err := io.ReadAll(io.LimitReader(out, 2*llm.MaxImageSize+16))
	if err != nil || len(encoded) > 2*llm.MaxImageSize+8 {
		cancel()
		_ = cmd.Wait()
		return llm.Image{}, errors.New("could not read PNG within the 20 MiB limit")
	}
	reader := hex.NewDecoder(bytes.NewReader(bytes.TrimSuffix(bytes.TrimSpace(encoded), []byte("»"))))
	image, readErr := llm.ReadImage(reader)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return llm.Image{}, errors.New("clipboard read timed out")
		}
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			return llm.Image{}, errNoClipboardImage
		}
		return llm.Image{}, readErr
	}
	if waitErr != nil {
		return llm.Image{}, errors.New("could not read clipboard image")
	}
	return image, nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func readImageFromCommand(ctx context.Context, name string, args ...string) (llm.Image, string, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, name, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return llm.Image{}, "", err
	}
	stderr := &limitedBuffer{max: 4096}
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		return llm.Image{}, "", err
	}
	image, readErr := llm.ReadImage(out)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return llm.Image{}, stderr.buf.String(), errors.New("clipboard read timed out")
		}
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			return llm.Image{}, stderr.buf.String(), errNoClipboardImage
		}
		return llm.Image{}, stderr.buf.String(), readErr
	}
	if waitErr != nil {
		return llm.Image{}, stderr.buf.String(), errors.New("could not read clipboard image")
	}
	return image, stderr.buf.String(), nil
}
