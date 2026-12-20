package llm

import (
	"fmt"
	"io"
	"net/http"
)

const MaxImageSize = 20 << 20

// ReadImage validates the bytes instead of trusting the file extension or MIME header.
func ReadImage(r io.Reader) (Image, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxImageSize+1))
	if err != nil {
		return Image{}, err
	}
	if len(data) > MaxImageSize {
		return Image{}, fmt.Errorf("image exceeds the %d MiB limit", MaxImageSize>>20)
	}
	media := http.DetectContentType(data)
	switch media {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return Image{MediaType: media, Data: data}, nil
	default:
		return Image{}, fmt.Errorf("unsupported image type %q; use PNG, JPEG, WEBP, or GIF", media)
	}
}
