package a2a

import (
	"encoding/base64"
	"testing"
)

func TestNewFilePartEncodesInlineBytes(t *testing.T) {
	part := NewFilePart("notes.txt", "text/plain", []byte("hello"))
	if part.Type != PartTypeFile || part.File == nil {
		t.Fatalf("part = %+v", part)
	}
	if part.File.Name == nil || *part.File.Name != "notes.txt" {
		t.Fatalf("name = %v", part.File.Name)
	}
	if part.File.MimeType == nil || *part.File.MimeType != "text/plain" {
		t.Fatalf("mime = %v", part.File.MimeType)
	}
	if part.File.Bytes == nil || *part.File.Bytes != base64.StdEncoding.EncodeToString([]byte("hello")) {
		t.Fatalf("bytes = %v", part.File.Bytes)
	}

	fallback := NewFilePart("", "", []byte("x"))
	if fallback.File == nil || fallback.File.MimeType == nil || *fallback.File.MimeType != "application/octet-stream" {
		t.Fatalf("fallback mime = %+v", fallback.File)
	}
	if fallback.File.Name != nil {
		t.Fatalf("empty name must be omitted, got %v", fallback.File.Name)
	}
}
