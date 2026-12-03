package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A Schema is one JSON Schema node, holding every keyword the published Agent
// Client Protocol schema uses and nothing else. A keyword this struct does not
// name is a keyword the generator has never seen, and [checkKnownKeywords]
// reports it rather than letting it be silently ignored. Where a known keyword
// is legal is the planner's to enforce: each planning step refuses the keywords
// it does not consume.
type Schema struct {
	Ref         string `json:"$ref"`
	Title       string `json:"title"`
	Description string `json:"description"`

	Type      TypeSet         `json:"type"`
	Format    string          `json:"format"`
	Const     json.RawMessage `json:"const"`
	Default   json.RawMessage `json:"default"`
	Minimum   *json.Number    `json:"minimum"`
	Maximum   *json.Number    `json:"maximum"`
	MinLength *uint64         `json:"minLength"`

	Properties map[string]*Schema `json:"properties"`
	Required   []string           `json:"required"`
	Items      *Schema            `json:"items"`

	AllOf []*Schema `json:"allOf"`
	AnyOf []*Schema `json:"anyOf"`
	OneOf []*Schema `json:"oneOf"`
	Not   *Schema   `json:"not"`

	AdditionalProperties  *BoolOrSchema `json:"additionalProperties"`
	UnevaluatedProperties *BoolOrSchema `json:"unevaluatedProperties"`
	Discriminator         *struct {
		PropertyName string `json:"propertyName"`
	} `json:"discriminator"`

	DefaultOnError   bool `json:"x-deserialize-default-on-error"`
	DefaultOnNull    bool `json:"x-deserialize-default-on-null"`
	SkipInvalidItems bool `json:"x-deserialize-skip-invalid-items"`

	Method     string `json:"x-method"`
	Side       string `json:"x-side"`
	DocsIgnore bool   `json:"x-docs-ignore"`

	// PropertyOrder is the order Properties appear in the document. Go maps do
	// not have one, and the generated field order, the encoded key order and the
	// golden fixtures all depend on it.
	PropertyOrder []string `json:"-"`

	// Keywords is every keyword this node actually carried, so an unrecognised
	// one can be reported with the node it was on.
	Keywords []string `json:"-"`
}

// knownKeywords is the closed set this generator implements, derived from the
// decoded fields' tags so that the allow-list and the decoder cannot disagree.
var knownKeywords = schemaKeywords()

func schemaKeywords() map[string]bool {
	known := make(map[string]bool)
	for field := range reflect.TypeFor[Schema]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			known[name] = true
		}
	}
	return known
}

func (s *Schema) UnmarshalJSON(data []byte) error {
	type plain Schema
	if err := json.Unmarshal(data, (*plain)(s)); err != nil {
		return err
	}
	top, err := objectKeys(data)
	if err != nil {
		return err
	}
	s.Keywords = top
	if raw, ok := rawProperty(data, "properties"); ok {
		order, keysErr := objectKeys(raw)
		if keysErr != nil {
			return keysErr
		}
		s.PropertyOrder = order
	}
	return nil
}

// A BoolOrSchema is a keyword whose value is either a boolean or a subschema,
// parsed once so that every pass reads the same answer.
type BoolOrSchema struct {
	Bool   *bool
	Schema *Schema
}

func (b *BoolOrSchema) UnmarshalJSON(data []byte) error {
	var flag bool
	if err := json.Unmarshal(data, &flag); err == nil {
		b.Bool = &flag
		return nil
	}
	b.Schema = new(Schema)
	return b.Schema.UnmarshalJSON(data)
}

// IsTrue reports the boolean true, which admits any value.
func (b *BoolOrSchema) IsTrue() bool { return b != nil && b.Bool != nil && *b.Bool }

// Nullable reports whether the schema permits null, either as a member of a type
// set or as an anyOf arm. The two spellings mean the same thing.
func (s *Schema) Nullable() bool {
	if s.Type.Has(jsonNull) {
		return true
	}
	for _, arm := range s.AnyOf {
		if arm.Type.Has(jsonNull) {
			return true
		}
	}
	return false
}

// definitionPointer is the prefix every local $ref carries.
const definitionPointer = "#/$defs/"

// RefName is the definition name a $ref points at, or the empty string.
func (s *Schema) RefName() string {
	name, local := strings.CutPrefix(s.Ref, definitionPointer)
	if !local {
		return ""
	}
	return name
}

// A reference may carry documentation and a field default. Any additional
// constraint would require a codec of its own.
func (s *Schema) directRef() string {
	if s.hasOnlyConstraints("$ref", "default") {
		return s.RefName()
	}
	return ""
}

func (s *Schema) isNullOnly() bool {
	return len(s.Type) == 1 && s.Type[0] == jsonNull && s.hasOnlyConstraints("type", "default")
}

// SoleRef unwraps a direct reference, a single-element allOf, or a reference
// with null alternatives. Field planning accounts separately for nullability.
func (s *Schema) SoleRef() string {
	if name := s.directRef(); name != "" {
		return name
	}
	if len(s.AllOf) == 1 && s.hasOnlyConstraints("allOf", "default") {
		return s.AllOf[0].directRef()
	}
	if !s.hasOnlyConstraints("anyOf", "default") {
		return ""
	}
	var ref string
	for _, arm := range s.AnyOf {
		if arm.isNullOnly() {
			continue
		}
		name := arm.directRef()
		if name == "" || ref != "" {
			return ""
		}
		ref = name
	}
	return ref
}

// Arms returns the union arms, whichever keyword spells them. The keyword decides
// nothing: what makes a union open is a `not` catch-all arm or a bare-typed arm.
func (s *Schema) Arms() []*Schema {
	if len(s.OneOf) > 0 {
		return s.OneOf
	}
	return s.AnyOf
}

// JSON Schema's type names, which several passes compare against.
const (
	jsonString  = "string"
	jsonInteger = "integer"
	jsonNumber  = "number"
	jsonBoolean = "boolean"
	jsonObject  = "object"
	jsonArray   = "array"
	jsonNull    = "null"
)

// A TypeSet is JSON Schema's `type`, which is either one name or a list of them.
type TypeSet []string

func (t *TypeSet) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*t = TypeSet{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf(`"type" is neither a name nor a list of names: %w`, err)
	}
	*t = many
	return nil
}

func (t TypeSet) Has(name string) bool {
	return slices.Contains(t, name)
}

// Base is the single type name that is not null, or the empty string when the
// set is empty or names more than one.
func (t TypeSet) Base() string {
	var base string
	for _, n := range t {
		if n == jsonNull {
			continue
		}
		if base != "" {
			return ""
		}
		base = n
	}
	return base
}

// Document is the whole schema file.
type Document struct {
	Defs map[string]*Schema `json:"$defs"`
}

// loadDocument validates the schema as JSON Schema, refuses keywords the
// generator does not implement, and decodes it.
func loadDocument(data []byte) (*Document, error) {
	standard, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode JSON Schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	const resource = "urn:acp:protocol"
	if addErr := compiler.AddResource(resource, standard); addErr != nil {
		return nil, fmt.Errorf("load JSON Schema: %w", addErr)
	}
	if _, compileErr := compiler.Compile(resource); compileErr != nil {
		return nil, fmt.Errorf("compile JSON Schema: %w", compileErr)
	}
	// Definitions need checking even when no root references them. Defaults are
	// annotations in JSON Schema, but become executable values in generated code.
	if validationErr := visitDefinitions(data, func(path string, node map[string]json.RawMessage) error {
		fragment := (&url.URL{Fragment: strings.TrimPrefix(path, "#")}).String()
		compiled, compileErr := compiler.Compile(resource + fragment)
		if compileErr != nil {
			return compileErr
		}
		if raw, present := node["default"]; present {
			value, decodeErr := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if decodeErr != nil {
				return decodeErr
			}
			if defaultErr := compiled.Validate(value); defaultErr != nil {
				return fmt.Errorf("%s: invalid default: %w", path, defaultErr)
			}
		}
		return nil
	}); validationErr != nil {
		return nil, fmt.Errorf("validate JSON Schema: %w", validationErr)
	}
	if keywordErr := checkKnownKeywords(data); keywordErr != nil {
		return nil, keywordErr
	}

	var doc Document
	if decodeErr := json.Unmarshal(data, &doc); decodeErr != nil {
		return nil, decodeErr
	}
	if len(doc.Defs) == 0 {
		return nil, errors.New("the schema has no $defs")
	}
	return &doc, nil
}

// objectKeys returns a JSON object's keys in document order.
func objectKeys(data []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("expected a JSON object, got %v", tok)
	}
	var keys []string
	for dec.More() {
		name, nameErr := dec.Token()
		if nameErr != nil {
			return nil, nameErr
		}
		key, ok := name.(string)
		if !ok {
			return nil, fmt.Errorf("expected a property name, got %v", name)
		}
		keys = append(keys, key)
		if skipErr := skipValue(dec); skipErr != nil {
			return nil, skipErr
		}
	}
	return keys, nil
}

// skipValue consumes one complete JSON value, including a nested object or
// array, so that the next token is the following property name.
func skipValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

func rawProperty(data []byte, name string) (json.RawMessage, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, false
	}
	raw, ok := top[name]
	return raw, ok
}

// checkKnownKeywords walks every node reachable from the document and reports
// the first keyword the generator does not implement. A generator that ignored
// what it did not understand would turn a schema bump that adds a constraint into
// types that silently do not enforce it.
func checkKnownKeywords(raw []byte) error {
	return visitDefinitions(raw, func(path string, node map[string]json.RawMessage) error {
		for _, key := range sortedKeys(node) {
			if !knownKeywords[key] {
				return fmt.Errorf("%s: unimplemented schema keyword %q", path, key)
			}
		}
		return nil
	})
}

func visitDefinitions(raw []byte, visit func(string, map[string]json.RawMessage) error) error {
	var top struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	// The raw document's own definitions, not the parsed ones: the parse silently
	// drops what it does not name, and what it drops is exactly what this exists
	// to find.
	for _, name := range sortedKeys(top.Defs) {
		if err := visitNode(definitionPointer+escapePointer(name), top.Defs[name], visit); err != nil {
			return err
		}
	}
	return nil
}

func visitNode(path string, node json.RawMessage, visit func(string, map[string]json.RawMessage) error) error {
	if kind(node) != '{' {
		return nil // a boolean or a scalar subschema has no keywords to check
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(node, &obj); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := visit(path, obj); err != nil {
		return err
	}
	for _, key := range sortedKeys(obj) {
		if err := visitChildren(path, key, obj[key], visit); err != nil {
			return err
		}
	}
	return nil
}

func visitChildren(path, key string, value json.RawMessage, visit func(string, map[string]json.RawMessage) error) error {
	switch key {
	case "properties":
		var props map[string]json.RawMessage
		if err := json.Unmarshal(value, &props); err != nil {
			return fmt.Errorf("%s/properties: %w", path, err)
		}
		for _, name := range sortedKeys(props) {
			if err := visitNode(path+"/properties/"+escapePointer(name), props[name], visit); err != nil {
				return err
			}
		}
	case "allOf", "anyOf", "oneOf":
		var list []json.RawMessage
		if err := json.Unmarshal(value, &list); err != nil {
			return fmt.Errorf("%s/%s: %w", path, key, err)
		}
		for i, arm := range list {
			if err := visitNode(fmt.Sprintf("%s/%s/%d", path, key, i), arm, visit); err != nil {
				return err
			}
		}
	case "items", "not", "additionalProperties", "unevaluatedProperties":
		return visitNode(path+"/"+key, value, visit)
	}
	return nil
}

func escapePointer(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "~", "~0"), "/", "~1")
}

// kind returns the first significant byte of a JSON value, which is enough to
// tell an object from anything else.
func kind(data []byte) byte {
	for _, b := range data {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return b
		}
	}
	return 0
}

// sortedKeys keeps every pass over the schema deterministic: a generator whose
// output, or whose first reported error, depends on map order cannot be checked
// by regenerating it.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
