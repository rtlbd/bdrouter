package mockupstream

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"strings"
)

const (
	defaultDimensions = 8
	maxDimensions     = 4096
)

// embeddingsCall holds the fields of an embeddings request that the mock reads.
type embeddingsCall struct {
	Model          string          `json:"model"`
	Input          embeddingsInput `json:"input"`
	Dimensions     *int            `json:"dimensions"`
	EncodingFormat string          `json:"encoding_format"`
}

// embeddingsInput accepts the four forms of the API: a text, a list of texts, a
// list of tokens, a list of token lists.
type embeddingsInput struct {
	text  string
	count int
}

func (in *embeddingsInput) UnmarshalJSON(b []byte) error {
	var text string
	if json.Unmarshal(b, &text) == nil {
		*in = embeddingsInput{text: text, count: 1}
		return nil
	}
	var texts []string
	if json.Unmarshal(b, &texts) == nil {
		*in = embeddingsInput{text: strings.Join(texts, "\n"), count: len(texts)}
		return nil
	}
	var tokens []int
	if json.Unmarshal(b, &tokens) == nil {
		*in = embeddingsInput{count: 1}
		return nil
	}
	var tokenLists [][]int
	err := json.Unmarshal(b, &tokenLists)
	*in = embeddingsInput{count: len(tokenLists)}
	return err
}

func (c *embeddingsCall) script() (json.RawMessage, error) { return findDirective(c.Input.text) }

func (c *embeddingsCall) answer(w http.ResponseWriter, r *http.Request, d Directive, _ int) error {
	dimensions := valueOr(c.Dimensions, defaultDimensions)
	if c.Input.count == 0 || dimensions < 1 || dimensions > maxDimensions {
		return writeError(w, http.StatusBadRequest, "The input is empty or the dimensions are out of range.")
	}
	data := make([]object, c.Input.count)
	for i := range data {
		var embedding any = vector(i, dimensions)
		if c.EncodingFormat == "base64" {
			embedding = encodeVector(vector(i, dimensions))
		}
		data[i] = object{"object": "embedding", "index": i, "embedding": embedding}
	}
	body := object{"object": "list", "data": data, "model": c.Model}
	if d.Scenario != MissingUsage {
		prompt := int64(defaultPromptTokens)
		if d.Usage != nil {
			prompt = valueOr(d.Usage.Prompt, prompt)
		}
		usage := object{"prompt_tokens": prompt, "total_tokens": prompt}
		if d.UsageCost != nil {
			usage["cost"] = *d.UsageCost
		}
		body["usage"] = usage
	}
	return answerUnary(w, r, d, body)
}

// vector returns made-up values that a float32 holds exactly.
func vector(index, dimensions int) []float32 {
	v := make([]float32, dimensions)
	for i := range v {
		v[i] = float32(index+i+1) / 8192
	}
	return v
}

func encodeVector(v []float32) string {
	b := make([]byte, 0, 4*len(v))
	for _, f := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
	}
	return base64.StdEncoding.EncodeToString(b)
}
