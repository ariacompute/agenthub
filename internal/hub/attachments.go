package hub

import "context"

// Attachment is one file the HTTP boundary resolved for a run.
//
// It travels on the context rather than on MessageSendParams for the same
// reason the ability package and the explicit MCP call do: a URI attachment is
// resolved against the caller's own shared files after authorization, and the
// resolved bytes must not be forgeable by another caller.
type Attachment struct {
	Name     string
	MimeType string
	Data     []byte
}

type attachmentsKey struct{}

// WithAttachments attaches the files a request carries. An empty list leaves
// the context untouched so connectors behave exactly as they did before
// attachments were routed.
func WithAttachments(ctx context.Context, attachments []Attachment) context.Context {
	if len(attachments) == 0 {
		return ctx
	}
	return context.WithValue(ctx, attachmentsKey{}, attachments)
}

// AttachmentsFrom reads the attachments resolved by the HTTP boundary.
func AttachmentsFrom(ctx context.Context) []Attachment {
	attachments, _ := ctx.Value(attachmentsKey{}).([]Attachment)
	return attachments
}
