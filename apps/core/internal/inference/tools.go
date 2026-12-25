package inference

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// toolList is empty and not nil when the body has an empty list.
type toolList []toolBody

type toolBody struct {
	Type     string `json:"type"`
	Function *struct {
		Name        string         `json:"name"`
		Description *string        `json:"description"`
		Parameters  jsontext.Value `json:"parameters"`
		Strict      *bool          `json:"strict"`
	} `json:"function"`
}

// toolChoice is none, auto, required, or function with the name of one. It is empty when the body has none.
type toolChoice aigateway.ToolChoice

func (c *toolChoice) decode(d *jsontext.Decoder) error {
	if d.PeekKind() != '{' {
		var word *string
		if err := json.UnmarshalDecode(d, &word); err != nil || word == nil {
			return err
		}
		if !slices.Contains([]string{"none", "auto", "required"}, *word) {
			return (*fault)(invalid("tool_choice", "The field tool_choice must be none, auto, required or an object that names a function."))
		}
		c.Mode = *word
		return nil
	}
	var body struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.UnmarshalDecode(d, &body); err != nil {
		return err
	}
	switch {
	case body.Type != "function":
		return (*fault)(invalid("tool_choice.type", "An object as tool_choice must have the type function."))
	case !functionName.MatchString(body.Function.Name):
		return (*fault)(invalid("tool_choice.function.name", wrongName))
	}
	c.Mode, c.Name = body.Type, body.Function.Name
	return nil
}

type responseFormat struct {
	Type       string `json:"type"`
	JSONSchema *struct {
		Name        string         `json:"name"`
		Description *string        `json:"description"`
		Schema      jsontext.Value `json:"schema"`
		Strict      *bool          `json:"strict"`
	} `json:"json_schema"`
}

// addTools checks the tools and the choice among them, and counts them.
func (c *chatCall) addTools(tools toolList, choice toolChoice, parallel *bool) *httpserver.APIError {
	switch {
	case tools != nil && len(tools) == 0:
		return invalid("tools", "The list of tools must not be empty.")
	case len(tools) == 0 && choice != (toolChoice{}):
		return invalid("tool_choice", "The field tool_choice needs tools.")
	case len(tools) == 0 && parallel != nil:
		return invalid("parallel_tool_calls", "The field parallel_tool_calls needs tools.")
	case len(tools) == 0:
		return nil
	}
	c.need("tools", canCallTools, catalog.ShapeTools)
	c.estimate.Instructions = 1
	names := make(map[string]bool, len(tools))
	for i, body := range tools {
		path := fmt.Sprintf("tools[%d]", i)
		tool, problem := c.tool(path, body)
		if problem != nil {
			return problem
		}
		if names[tool.Name] {
			return invalid(path+".function.name", "The names of the functions must differ.")
		}
		names[tool.Name] = true
		c.estimate.Tools++
		c.estimate.AddDense(tool.Name)
		c.estimate.AddDense(tool.Description)
		c.estimate.AddDense(string(tool.Parameters))
		c.upstream.Tools = append(c.upstream.Tools, tool)
	}
	if problem := c.choose(choice, names); problem != nil {
		return problem
	}
	if parallel != nil {
		c.upstream.ParallelToolCalls = parallel
		if *parallel {
			c.need("parallel_tool_calls", canCallTools, catalog.ShapeParallelToolCalls)
		}
	}
	return nil
}

func (c *chatCall) tool(path string, body toolBody) (aigateway.Tool, *httpserver.APIError) {
	none := aigateway.Tool{}
	switch {
	case body.Type == "":
		return none, invalid(path+".type", "A tool needs a type.")
	case body.Type != "function":
		return none, unsupported(path+".type", "Only functions are supported as tools.")
	case body.Function == nil:
		return none, invalid(path+".function", "A tool needs its function.")
	}
	f, path := body.Function, path+".function"
	if !functionName.MatchString(f.Name) {
		return none, invalid(path+".name", wrongName)
	}
	description, problem := describe(f.Description, path+".description")
	if problem != nil {
		return none, problem
	}
	parameters, problem := c.parameters(f.Parameters, path+".parameters")
	if problem != nil {
		return none, problem
	}
	if f.Strict != nil && !*f.Strict {
		c.need(path+".strict", canCallTools, catalog.ShapeNotStrict)
	}
	return aigateway.Tool{Name: f.Name, Description: description, Parameters: parameters, Strict: f.Strict}, nil
}

func describe(text *string, param string) (string, *httpserver.APIError) {
	if text == nil {
		return "", nil
	}
	if utf8.RuneCountInString(*text) > maxDescription {
		return "", invalid(param, fmt.Sprintf("A description may have at most %d characters.", maxDescription))
	}
	return *text, nil
}

func (c *chatCall) choose(choice toolChoice, names map[string]bool) *httpserver.APIError {
	const param = "tool_choice"
	switch choice.Mode {
	case "":
		return nil
	case "none":
		c.need(param, canCallTools, catalog.ShapeToolChoiceNone)
	case "required":
		c.need(param, canBeForced, catalog.ShapeToolChoiceRequired)
	case "function":
		if !names[choice.Name] {
			return invalid(param+".function.name", "The function must be one of the tools.")
		}
		c.need(param, canBeForced, catalog.ShapeToolChoiceFunction)
		c.estimate.AddDense(choice.Name)
	}
	c.upstream.ToolChoice = (*aigateway.ToolChoice)(&choice)
	return nil
}

// addFormat checks the format of the answer and counts its schema.
func (c *chatCall) addFormat(format *responseFormat) *httpserver.APIError {
	if format == nil {
		return nil
	}
	const param, path = "response_format", "response_format.json_schema"
	body := format.JSONSchema
	switch format.Type {
	case "text", "json_object":
		if body != nil {
			return invalid(path, "Only the type json_schema has this field.")
		}
		if format.Type == "json_object" {
			c.need(param, canJSONObject, catalog.ShapeJSONObject)
			c.estimate.Instructions = 1
			c.upstream.ResponseFormat = &aigateway.ResponseFormat{Type: format.Type}
		}
		return nil // text is what a model answers without any format
	case "json_schema":
	default:
		return invalid(param+".type", "The type must be text, json_object or json_schema.")
	}
	if body == nil {
		return invalid(path, "The type json_schema needs this field.")
	}
	if !functionName.MatchString(body.Name) {
		return invalid(path+".name", wrongName)
	}
	description, problem := describe(body.Description, path+".description")
	if problem != nil {
		return problem
	}
	if problem := checkSchema(body.Schema, path+".schema"); problem != nil {
		return problem
	}
	if !numbersInRange(body.Schema) {
		return invalid(path+".schema", "A number in the schema is too large.")
	}
	schema := slices.Clone(body.Schema)
	if err := schema.Compact(); err != nil {
		return invalid(path+".schema", wrongSchema)
	}
	c.need(param, canJSONSchema, catalog.ShapeJSONSchema)
	if description != "" {
		c.need(path+".description", canJSONSchema, catalog.ShapeJSONSchemaDescription)
	}
	if body.Strict != nil && !*body.Strict {
		c.need(path+".strict", canJSONSchema, catalog.ShapeNotStrict)
	}
	c.estimate.Instructions = 1
	c.estimate.AddDense(body.Name)
	c.estimate.AddDense(description)
	c.estimate.AddDense(string(schema))
	c.upstream.ResponseFormat = &aigateway.ResponseFormat{
		Type: format.Type, Name: body.Name, Description: description, Schema: []byte(schema), Strict: body.Strict,
	}
	return nil
}

const wrongSchema = "A schema must be a JSON object."

// checkSchema checks what holds for every schema. The number of names in an object was checked with the
// whole body.
func checkSchema(schema jsontext.Value, param string) *httpserver.APIError {
	if schema.Kind() != '{' {
		return invalid(param, wrongSchema)
	}
	d := jsontext.NewDecoder(bytes.NewReader(schema))
	reference := false // the last token was the name $ref
	for {
		token, err := d.ReadToken()
		if err != nil {
			return invalid(param, wrongSchema) // cannot happen: the text was read before
		}
		if d.StackDepth() > maxLevels {
			return invalid(param, fmt.Sprintf("A schema may have at most %d levels.", maxLevels))
		}
		if d.StackDepth() == 0 {
			return nil
		}
		if token.Kind() != '"' {
			reference = false
			continue
		}
		// Nobody may be made to fetch a schema from elsewhere.
		if reference && !strings.HasPrefix(token.String(), "#") {
			return unsupported(param, "A $ref in a schema must begin with #.")
		}
		// In an object the names have odd places: with a name, the length so far is odd.
		kind, length := d.StackIndex(d.StackDepth())
		reference = kind == '{' && length%2 == 1 && token.String() == "$ref"
	}
}

// parameters checks the schema of the arguments of a function and returns it in the order in which it was
// written, with the numbers in the form of the gateway. The gateway knows the keywords at its root and loses
// any other one without a word, so Core refuses what it does not know there. Below the root everything passes.
func (c *chatCall) parameters(schema jsontext.Value, path string) ([]byte, *httpserver.APIError) {
	if schema == nil || schema.Kind() == 'n' {
		schema = jsontext.Value("{}")
	}
	if problem := checkSchema(schema, path); problem != nil {
		return nil, problem
	}
	d := jsontext.NewDecoder(bytes.NewReader(schema))
	_, _ = d.ReadToken() // checkSchema has read it all, so nothing fails here
	var members []string
	typed, described := false, false // whether type and properties are there
	for d.PeekKind() == '"' {
		token, _ := d.ReadToken()
		name := token.String()
		value, err := d.ReadValue()
		if err != nil {
			return nil, invalid(path, wrongSchema)
		}
		ok := false
		param := memberPath(path, name)
		switch name {
		case "$schema", "$id": // they say nothing about the arguments, and many generators write them
			continue
		case "type":
			typed, ok = true, isString(value, "object")
		case "properties":
			described, ok = true, value.Kind() == '{'
		case "required":
			ok = isStringList(value)
		case "additionalProperties":
			ok = value.Kind() == '{' || value.Kind() == 't' || value.Kind() == 'f'
		case "description":
			ok = value.Kind() == '"'
			c.need(param, canCallTools, catalog.ShapeSchemaDescription)
		case "title":
			ok = value.Kind() == '"'
			c.need(param, canCallTools, catalog.ShapeSchemaTitle)
		case "$defs":
			ok = value.Kind() == '{'
			c.need(param, canCallTools, catalog.ShapeSchemaDefs)
		case "definitions":
			ok = value.Kind() == '{'
			c.need(param, canCallTools, catalog.ShapeSchemaDefinitions)
		default:
			return nil, unsupported(param, "This keyword is not supported at the root of the parameters of a function.")
		}
		if !ok {
			return nil, invalid(param, "The parameters of a function must be a JSON Schema for an object.")
		}
		if !numbersSurvive(value) {
			return nil, unsupported(param, "A number in the parameters of a function has more digits than BDRouter can pass on.")
		}
		// The numbers get the form in which the gateway writes them (CT-29). It can be longer than the one of
		// the customer, 9e20 has 21 digits there, and the hold must cover what arrives at the provider.
		text := value.Clone()
		if err := text.Compact(jsontext.CanonicalizeRawInts(true), jsontext.CanonicalizeRawFloats(true)); err != nil {
			return nil, invalid(path, wrongSchema)
		}
		members = append(members, `"`+name+`":`+string(text)) // one of the names above, so there is nothing to escape
	}
	// The gateway would add both, the type as an empty word.
	if !described {
		members = slices.Insert(members, 0, `"properties":{}`)
	}
	if !typed {
		members = slices.Insert(members, 0, `"type":"object"`)
	}
	return []byte("{" + strings.Join(members, ",") + "}"), nil
}

// numbers returns the text of every number in the value, which was read before.
func numbers(value jsontext.Value) iter.Seq[string] {
	return func(yield func(string) bool) {
		d := jsontext.NewDecoder(bytes.NewReader(value))
		for {
			token, err := d.ReadToken()
			if err != nil || token.Kind() == '0' && !yield(token.String()) {
				return
			}
		}
	}
}

// numbersInRange reports whether a float64 can hold every number in the value, exactly or not. The gateway
// reads the schema of an answer into such numbers and forwards its text as it was written. It refuses the
// whole request when one is too large (CT-29), which would look like a fault of the gateway.
func numbersInRange(value jsontext.Value) bool {
	for text := range numbers(value) {
		if _, err := strconv.ParseFloat(text, 64); err != nil {
			return false
		}
	}
	return true
}

// numbersSurvive reports whether every number in the value keeps its value as a float64. The gateway reads
// the parameters of a tool into such numbers and writes them again (CT-29), so another one would reach the
// provider changed, and nobody would say so.
func numbersSurvive(value jsontext.Value) bool {
	for text := range numbers(value) {
		number, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return false // too large
		}
		digits, exponent, ok := decimalOf(text)
		again, power, _ := decimalOf(strconv.FormatFloat(number, 'e', -1, 64))
		if !ok || digits != again || exponent != power {
			return false
		}
	}
	return true
}

// decimalOf splits a number of JSON into its digits, without zeros at either end, and the power of ten of the
// last one. Two numbers are the same when both agree. It never writes out a large power of ten.
func decimalOf(text string) (digits string, exponent int, ok bool) {
	text, power, _ := strings.Cut(strings.ToLower(strings.TrimPrefix(text, "-")), "e")
	if power != "" {
		var err error
		if exponent, err = strconv.Atoi(power); err != nil {
			return "", 0, false
		}
	}
	whole, fraction, _ := strings.Cut(text, ".")
	exponent -= len(fraction)
	all := strings.TrimLeft(whole+fraction, "0")
	if digits = strings.TrimRight(all, "0"); digits == "" {
		return "", 0, true
	}
	return digits, exponent + len(all) - len(digits), true
}

// memberPath adds a name of the customer to a path, as fieldPath does.
func memberPath(path, name string) string {
	if path += "." + name; len(path) > maxParamLength {
		return ""
	}
	return path
}

func isString(value jsontext.Value, want string) bool {
	text, err := jsontext.AppendUnquote(nil, value)
	return err == nil && string(text) == want
}

func isStringList(value jsontext.Value) bool {
	if value.Kind() != '[' {
		return false
	}
	d := jsontext.NewDecoder(bytes.NewReader(value))
	_, _ = d.ReadToken()
	for d.PeekKind() == '"' {
		if d.SkipValue() != nil {
			return false
		}
	}
	return d.PeekKind() == ']'
}
