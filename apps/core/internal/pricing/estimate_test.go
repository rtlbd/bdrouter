package pricing

import "testing"

func TestInputEstimate(t *testing.T) {
	for text, want := range map[string]InputEstimate{
		"":                      {TextParts: 1},
		"hello":                 {ASCIIBytes: 5, TextParts: 1},
		"\u0986\u09ae\u09bf ok": {ASCIIBytes: 3, NonASCIICodepoints: 3, TextParts: 1}, // Bengali
		"\U0001f600":            {NonASCIICodepoints: 1, TextParts: 1},
	} {
		var got InputEstimate
		got.Add(text)
		if got != want {
			t.Errorf("%q: got %+v, want %+v", text, got, want)
		}
	}
	if got := (InputEstimate{ASCIIBytes: 4, NonASCIICodepoints: 5, TextParts: 2}).Tokens(); got != 2+10+16 {
		t.Errorf("got %d tokens, want 28", got)
	}
}

// Dense text counts by the byte, whatever it is, and a tool result is not ordinary text at the same time.
func TestDenseEstimate(t *testing.T) {
	var got InputEstimate
	got.AddDense("[1,2,3]")
	got.AddDense("\u0986") // three bytes
	if got != (InputEstimate{DenseBytes: 10}) || got.Tokens() != 10 {
		t.Errorf("got %+v, %d tokens", got, got.Tokens())
	}
	got.Tools, got.Instructions, got.Images, got.TokensPerImage = 3, 1, 2, 1000
	if want := int64(10 + 3*16 + 512 + 2*1000); got.Tokens() != want {
		t.Errorf("got %d tokens, want %d", got.Tokens(), want)
	}
}
