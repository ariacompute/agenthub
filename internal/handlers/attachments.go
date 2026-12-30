package handlers

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"agenthub/internal/a2a"
	"agenthub/internal/files"
	"agenthub/internal/httputil"
	"agenthub/internal/hub"
)

const (
	defaultAttachmentName = "attachment.bin"
	// inlineAttachmentLimit bounds one decoded inline file part. With a 1 MiB
	// /a2a body cap, base64 expands raw bytes by 4/3, so 700 KiB is the largest
	// decoded file that can reach this guard instead of hitting the wire cap
	// first (v31-N2). Larger inline files get 413 file_too_large from either
	// this check or the wire cap.
	inlineAttachmentLimit = 700 << 10
)

// attachmentContext resolves the file parts of a message into attachments the
// hub can hand to connectors. A message without file parts leaves the context
// untouched.
func (d Deps) attachmentContext(ctx context.Context, r *http.Request, parts []a2a.Part) (context.Context, error) {
	hasFile := false
	for _, part := range parts {
		if part.Type == a2a.PartTypeFile {
			hasFile = true
			break
		}
	}
	if !hasFile {
		return ctx, nil
	}
	attachments, err := d.resolveAttachments(ctx, r, parts)
	if err != nil {
		return ctx, err
	}
	return hub.WithAttachments(ctx, attachments), nil
}

func (d Deps) resolveAttachments(ctx context.Context, r *http.Request, parts []a2a.Part) ([]hub.Attachment, error) {
	resolved := make([]hub.Attachment, 0, len(parts))
	for _, part := range parts {
		if part.Type != a2a.PartTypeFile {
			continue
		}
		attachment, err := d.resolveFilePart(ctx, r, part.File)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, attachment)
	}
	return resolved, nil
}

func (d Deps) resolveFilePart(ctx context.Context, r *http.Request, file *a2a.FileContent) (hub.Attachment, error) {
	if file == nil {
		return hub.Attachment{}, files.ErrUnsupported
	}
	name := ""
	if file.Name != nil {
		name = strings.TrimSpace(*file.Name)
	}
	mimeType := ""
	if file.MimeType != nil {
		mimeType = strings.TrimSpace(*file.MimeType)
	}
	// Inline bytes win when both fields are set: the caller already sent the
	// content and no lookup is needed.
	if file.Bytes != nil && strings.TrimSpace(*file.Bytes) != "" {
		encoded := strings.TrimSpace(*file.Bytes)
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(encoded)
			if err != nil {
				return hub.Attachment{}, files.ErrUnsupported
			}
		}
		if len(raw) == 0 {
			return hub.Attachment{}, files.ErrUnsupported
		}
		if len(raw) > inlineAttachmentLimit {
			return hub.Attachment{}, files.ErrTooLarge
		}
		return hub.Attachment{
			Name:     attachmentName(name),
			MimeType: attachmentMIME(mimeType, raw),
			Data:     raw,
		}, nil
	}
	if file.URI != nil {
		id, ok := fileIDFromURI(*file.URI)
		if !ok {
			return hub.Attachment{}, files.ErrUnsupported
		}
		if d.Files == nil || !d.Files.Enabled() {
			return hub.Attachment{}, files.ErrDisabled
		}
		owner := callerID(r)
		if owner == "" {
			return hub.Attachment{}, files.ErrForbidden
		}
		meta, body, _, err := d.Files.Download(ctx, id, owner)
		if err != nil {
			return hub.Attachment{}, err
		}
		defer func() { _ = body.Close() }()
		limit := d.Files.MaxBytes()
		if limit <= 0 {
			limit = files.DefaultMaxBytes
		}
		raw, err := io.ReadAll(io.LimitReader(body, limit+1))
		if err != nil {
			return hub.Attachment{}, files.ErrStore
		}
		if int64(len(raw)) > limit {
			return hub.Attachment{}, files.ErrTooLarge
		}
		if len(raw) == 0 {
			return hub.Attachment{}, files.ErrUnsupported
		}
		if name == "" {
			name = meta.Name
		}
		if mimeType == "" {
			mimeType = meta.MIME
		}
		return hub.Attachment{
			Name:     attachmentName(name),
			MimeType: attachmentMIME(mimeType, raw),
			Data:     raw,
		}, nil
	}
	return hub.Attachment{}, files.ErrUnsupported
}

func attachmentName(name string) string {
	if strings.TrimSpace(name) == "" {
		return defaultAttachmentName
	}
	return files.SanitizeName(name)
}

func attachmentMIME(claimed string, data []byte) string {
	claimed = strings.TrimSpace(claimed)
	if claimed != "" {
		if parsed, _, err := mime.ParseMediaType(claimed); err == nil && parsed != "" && parsed != "application/octet-stream" {
			return parsed
		}
	}
	if detected := http.DetectContentType(data); detected != "" {
		if parsed, _, err := mime.ParseMediaType(detected); err == nil && parsed != "" {
			return parsed
		}
	}
	if claimed != "" {
		if parsed, _, err := mime.ParseMediaType(claimed); err == nil && parsed != "" {
			return parsed
		}
	}
	return "application/octet-stream"
}

// fileIDFromURI accepts the local shared-file URLs a caller can reference:
// /api/files/{id}/content, /api/files/{id}, and the bare file id. It never
// fetches a remote URL — an arbitrary URI is not an attachment source.
func fileIDFromURI(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "file_") && !strings.ContainsAny(s, "/?#") {
		return s, true
	}
	path := s
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	parsed, err := url.Parse(path)
	if err != nil || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	cleaned := strings.TrimSuffix(strings.TrimSuffix(parsed.Path, "/"), "/content")
	const prefix = "/api/files/"
	if !strings.HasPrefix(cleaned, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(cleaned, prefix)
	if id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// attachmentRPCError keeps the local machine code in the JSON-RPC message so a
// client can localise it, the same shape hub.adapterError uses.
func attachmentRPCError(err error) *a2a.Error {
	local := httputil.AsError(err).Code
	rpc := a2a.NewError(a2a.CodeInvalidParams, string(local))
	rpc.Data = map[string]string{"code": string(local)}
	return rpc
}
