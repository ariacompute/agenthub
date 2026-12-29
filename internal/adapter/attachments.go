package adapter

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"

	"agenthub/internal/a2a"
)

// Limits on how much of one attachment enters a text-shaped prompt or a model
// message. The /a2a body caps inline attachments around 700 KiB; URI
// attachments can be larger, so anything beyond the budget is truncated with a
// visible marker rather than silently dropped or shipped whole.
const (
	maxAttachmentPromptBytes = 1 << 20
	maxAttachmentTextBytes   = 256 << 10
	maxAttachmentBinaryBytes = 256 << 10
)

type resolvedAttachment struct {
	Name     string
	MimeType string
	Data     []byte
	URI      string
}

// fileAttachments extracts the file parts of an invocation that carry content
// or a URI. Non-file parts and empty file parts are ignored.
func fileAttachments(parts []a2a.Part) []resolvedAttachment {
	out := make([]resolvedAttachment, 0, len(parts))
	for _, part := range parts {
		if part.Type != a2a.PartTypeFile || part.File == nil {
			continue
		}
		att := resolvedAttachment{}
		if part.File.Name != nil {
			att.Name = strings.TrimSpace(*part.File.Name)
		}
		if part.File.MimeType != nil {
			att.MimeType = strings.TrimSpace(*part.File.MimeType)
		}
		if part.File.URI != nil {
			att.URI = strings.TrimSpace(*part.File.URI)
		}
		if part.File.Bytes != nil && strings.TrimSpace(*part.File.Bytes) != "" {
			encoded := strings.TrimSpace(*part.File.Bytes)
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				raw, err = base64.RawStdEncoding.DecodeString(encoded)
			}
			if err != nil {
				continue
			}
			att.Data = raw
		}
		if len(att.Data) == 0 && att.URI == "" {
			continue
		}
		if att.Name == "" {
			att.Name = "attachment"
		}
		if att.MimeType == "" {
			att.MimeType = "application/octet-stream"
		}
		out = append(out, att)
	}
	return out
}

func hasFileParts(parts []a2a.Part) bool {
	return len(fileAttachments(parts)) > 0
}

func isTextMIME(mimeType string) bool {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(m, "text/") {
		return true
	}
	switch m {
	case "application/json", "application/xml", "application/javascript",
		"application/x-javascript", "application/yaml", "application/x-yaml",
		"application/x-ndjson", "application/csv", "application/x-sh":
		return true
	}
	return strings.HasSuffix(m, "+json") || strings.HasSuffix(m, "+xml")
}

func isTextData(data []byte) bool {
	return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0
}

func truncateBytes(data []byte, limit int) ([]byte, bool) {
	if limit <= 0 || len(data) <= limit {
		return data, false
	}
	return data[:limit], true
}

// promptWithAttachments renders attachments into the prompt for connectors that
// only accept text. With no file parts it returns prompt unchanged.
func promptWithAttachments(prompt string, parts []a2a.Part) string {
	atts := fileAttachments(parts)
	if len(atts) == 0 {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	used := 0
	for _, att := range atts {
		header := fmt.Sprintf("\n\n[Attachment: %s (%s, %d bytes)]", att.Name, att.MimeType, len(att.Data))
		if len(att.Data) == 0 {
			header = fmt.Sprintf("\n\n[Attachment: %s (%s)]\nURI: %s", att.Name, att.MimeType, att.URI)
			if used+len(header) > maxAttachmentPromptBytes {
				b.WriteString("\n\n[Further attachments omitted]")
				break
			}
			b.WriteString(header)
			used += len(header)
			continue
		}
		var body string
		if isTextMIME(att.MimeType) && isTextData(att.Data) {
			raw, truncated := truncateBytes(att.Data, maxAttachmentTextBytes)
			body = string(raw)
			if truncated {
				body += fmt.Sprintf("\n[truncated: %d of %d bytes shown]", len(raw), len(att.Data))
			}
		} else {
			raw, truncated := truncateBytes(att.Data, maxAttachmentBinaryBytes)
			body = base64.StdEncoding.EncodeToString(raw)
			if truncated {
				body += fmt.Sprintf("\n[truncated: %d of %d bytes shown]", len(raw), len(att.Data))
			}
		}
		remaining := maxAttachmentPromptBytes - used
		if len(header)+len(body) > remaining {
			b.WriteString("\n\n[Further attachments omitted]")
			break
		}
		b.WriteString(header)
		b.WriteString("\n")
		b.WriteString(body)
		used += len(header) + len(body)
	}
	return b.String()
}

// modelContent builds the OpenAI-compatible user content for a prompt plus its
// attachments. With no file parts it returns the plain string unchanged.
func modelContent(prompt string, parts []a2a.Part) any {
	atts := fileAttachments(parts)
	if len(atts) == 0 {
		return prompt
	}
	content := make([]map[string]any, 0, len(atts)*2+1)
	content = append(content, map[string]any{"type": "text", "text": prompt})
	used := 0
	for _, att := range atts {
		content = append(content, map[string]any{
			"type": "text",
			"text": fmt.Sprintf("[Attachment: %s (%s, %d bytes)]", att.Name, att.MimeType, len(att.Data)),
		})
		if len(att.Data) == 0 {
			if att.URI != "" {
				content = append(content, map[string]any{"type": "text", "text": "URI: " + att.URI})
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(att.MimeType), "image/") {
			dataURL := "data:" + att.MimeType + ";base64," + base64.StdEncoding.EncodeToString(att.Data)
			content = append(content, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": dataURL},
			})
			continue
		}
		if used >= maxAttachmentPromptBytes {
			content = append(content, map[string]any{"type": "text", "text": "[Further attachments omitted]"})
			break
		}
		var body string
		if isTextMIME(att.MimeType) && isTextData(att.Data) {
			raw, truncated := truncateBytes(att.Data, maxAttachmentTextBytes)
			body = string(raw)
			if truncated {
				body += fmt.Sprintf("\n[truncated: %d of %d bytes shown]", len(raw), len(att.Data))
			}
		} else {
			raw, truncated := truncateBytes(att.Data, maxAttachmentBinaryBytes)
			body = "base64:\n" + base64.StdEncoding.EncodeToString(raw)
			if truncated {
				body += fmt.Sprintf("\n[truncated: %d of %d bytes shown]", len(raw), len(att.Data))
			}
		}
		used += len(body)
		content = append(content, map[string]any{"type": "text", "text": body})
	}
	return content
}
