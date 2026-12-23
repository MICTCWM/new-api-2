package common

// ChatDelta carries the billing text and independent visibility flags for one
// chat frame. When OK is false, callers must use the regular Go DTO path.
type ChatDelta struct {
	Content, Reasoning           string
	HasContent, HasReasoning, OK bool
}
