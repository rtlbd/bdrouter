package pricing

import "unicode/utf8"

// Parameters of the input estimate (docs/BILLING_DESIGN.md section 5.1). They are starting
// values: nobody has measured them against a real tokenizer yet.
const (
	asciiBytesPerToken    = 3
	tokensPerNonASCII     = 2 // k_family
	overheadTokensPerPart = 8 // role and message framing; also counted for every further part, and once for a message without text

	overheadTokensPerTool     = 16  // the frame of a definition or of a call
	overheadTokensPerGuidance = 512 // what a provider adds by itself when there are tools or a response format
)

// InputEstimate counts what the upper bound of the input tokens is computed from.
type InputEstimate struct {
	ASCIIBytes         int64 `json:"ascii_bytes"`
	NonASCIICodepoints int64 `json:"non_ascii_codepoints"`
	TextParts          int64 `json:"text_parts"`

	DenseBytes     int64 `json:"dense_bytes,omitempty"`      // see AddDense
	Tools          int64 `json:"tools,omitempty"`            // definitions and calls
	Instructions   int64 `json:"instructions,omitempty"`     // 1 with tools or a response format
	Images         int64 `json:"images,omitempty"`           // in all messages
	TokensPerImage int64 `json:"tokens_per_image,omitempty"` // of the model
}

// Add counts one text part of a message.
func (e *InputEstimate) Add(text string) {
	runes := int64(utf8.RuneCountInString(text))
	ascii := int64(0)
	for i := range len(text) {
		if text[i] < utf8.RuneSelf {
			ascii++
		}
	}
	e.TextParts++
	e.ASCIIBytes += ascii
	e.NonASCIICodepoints += runes - ascii
}

// AddDense counts JSON, and the names, ids and results of tools, where short tokens are common. A tokenizer that
// works on bytes gives at most one token for each byte, so that is what they count.
func (e *InputEstimate) AddDense(text string) { e.DenseBytes += int64(len(text)) }

// Tokens returns an upper bound of the input tokens, not a typical value.
func (e InputEstimate) Tokens() int64 {
	return (e.ASCIIBytes+asciiBytesPerToken-1)/asciiBytesPerToken +
		e.NonASCIICodepoints*tokensPerNonASCII +
		e.TextParts*overheadTokensPerPart +
		e.DenseBytes + e.Tools*overheadTokensPerTool + e.Instructions*overheadTokensPerGuidance +
		e.Images*e.TokensPerImage
}
