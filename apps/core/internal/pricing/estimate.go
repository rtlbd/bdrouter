package pricing

import "unicode/utf8"

// Parameters of the input estimate (docs/BILLING_DESIGN.md section 5.1). They are starting
// values: nobody has measured them against a real tokenizer yet.
const (
	asciiBytesPerToken    = 3
	tokensPerNonASCII     = 2 // k_family
	overheadTokensPerPart = 8 // role and message framing; also counted for every further part
)

// InputEstimate counts what the upper bound of the input tokens is computed from.
type InputEstimate struct {
	ASCIIBytes         int64 `json:"ascii_bytes"`
	NonASCIICodepoints int64 `json:"non_ascii_codepoints"`
	TextParts          int64 `json:"text_parts"`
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

// Tokens returns an upper bound of the input tokens, not a typical value.
func (e InputEstimate) Tokens() int64 {
	return (e.ASCIIBytes+asciiBytesPerToken-1)/asciiBytesPerToken +
		e.NonASCIICodepoints*tokensPerNonASCII +
		e.TextParts*overheadTokensPerPart
}
