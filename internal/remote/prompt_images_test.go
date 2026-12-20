package remote

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"qcode/internal/session"
)

func TestReadPromptWithLargeTextAndImages(t *testing.T) {
	text := strings.Repeat("a", 70000)
	meta, err := json.Marshal(session.PromptSubmission{AgentID: "main", Prompt: text})
	if err != nil {
		t.Fatal(err)
	}
	var input session.PromptSubmission
	if err := readPrompt(httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(meta)), &input); err != nil || input.Prompt != text {
		t.Fatalf("large JSON prompt: %v", err)
	}
	for _, valid := range []bool{true, false} {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		if err := w.WriteField("prompt", string(meta)); err != nil {
			t.Fatal(err)
		}
		for _, data := range []string{"GIF89a" + text, "\x89PNG\r\n\x1a\n"} {
			part, err := w.CreateFormFile("image", "file.png")
			if err != nil {
				t.Fatal(err)
			}
			if !valid {
				data = "not an image"
			}
			if _, err := part.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		var got session.PromptSubmission
		err := readPrompt(req, &got)
		if !valid {
			if err == nil {
				t.Fatal("accepted text as an image")
			}
			continue
		}
		if err != nil || got.Prompt != text || len(got.Images) != 2 || got.Images[0].MediaType != "image/gif" || got.Images[1].MediaType != "image/png" {
			t.Fatalf("multipart prompt: %v, %d images", err, len(got.Images))
		}
	}
}
