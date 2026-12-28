package main

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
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
// name is rejected at its source location. Where a known keyword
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

// schemaFields maps each keyword to the field its tag names. The decoder also
// records presence, including false and null, for the planner's constraint checks.
var schemaFields = func() map[string]int {
	fields := make(map[string]int)
	for field := range reflect.TypeFor[Schema]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields[name] = field.Index[0]
		}
	}
	return fields
}()

func (s *Schema) decode(in *jsontext.Decoder) error {
	return readObject(in, func(key string) error {
		index, ok := schemaFields[key]
		if !ok {
			return fmt.Errorf("#%s: unimplemented schema keyword %q", in.StackPointer().Parent(), key)
		}
		s.Keywords = append(s.Keywords, key)
		if key == "properties" {
			s.Properties = make(map[string]*Schema)
			return readObject(in, func(name string) error {
				var property Schema
				if err := jsonv2.UnmarshalDecode(in, &property); err != nil {
					return err
				}
				s.Properties[name] = &property
				s.PropertyOrder = append(s.PropertyOrder, name)
				return nil
			})
		}
		field := reflect.ValueOf(s).Elem().Field(index)
		return jsonv2.UnmarshalDecode(in, field.Addr().Interface())
	})
}

// readObject gives the consumer each member name in source order and leaves
// the decoder at its value.
func readObject(in *jsontext.Decoder, member func(string) error) error {
	start, err := in.ReadToken()
	if err != nil {
		return err
	}
	if start.Kind() != '{' {
		return fmt.Errorf("expected a schema object, got %s", start.Kind())
	}
	for in.PeekKind() != '}' {
		name, readErr := in.ReadToken()
		if readErr != nil {
			return readErr
		}
		if memberErr := member(name.String()); memberErr != nil {
			return memberErr
		}
	}
	_, err = in.ReadToken()
	return err
}

// A BoolOrSchema is a keyword whose value is either a boolean or a subschema,
// parsed once so that every pass reads the same answer.
type BoolOrSchema struct {
	Bool   *bool
	Schema *Schema
}

func (b *BoolOrSchema) UnmarshalJSONFrom(in *jsontext.Decoder) error {
	switch in.PeekKind() {
	case 't', 'f':
		return jsonv2.UnmarshalDecode(in, &b.Bool)
	default:
		return jsonv2.UnmarshalDecode(in, &b.Schema)
	}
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

// directRef is the definition a bare reference names, or the empty string. A
// reference may carry documentation and a field default; any additional constraint
// would require a codec of its own.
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
	standard, parseErr := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if parseErr != nil {
		return nil, fmt.Errorf("decode JSON Schema: %w", parseErr)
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
	// Every typed subschema, including one in an unreferenced definition, is
	// checked at the pointer where it was decoded. JSON Schema treats defaults
	// as annotations; the generator uses them as executable values.
	nodes := jsonv2.UnmarshalFromFunc(func(in *jsontext.Decoder, node *Schema) error {
		if err := node.decode(in); err != nil {
			return err
		}
		path := in.StackPointer()
		fragment := (&url.URL{Fragment: string(path)}).String()
		compiled, err := compiler.Compile(resource + fragment)
		if err != nil || node.Default == nil {
			return err
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(node.Default))
		if err != nil {
			return err
		}
		if validateErr := compiled.Validate(value); validateErr != nil {
			return fmt.Errorf("#%s: invalid default: %w", path, validateErr)
		}
		return nil
	})
	var doc Document
	if err := jsonv2.Unmarshal(data, &doc, jsonv2.WithUnmarshalers(nodes)); err != nil {
		return nil, fmt.Errorf("decode schema definitions: %w", err)
	}
	if len(doc.Defs) == 0 {
		return nil, errors.New("the schema has no $defs")
	}
	return &doc, nil
}

// sortedKeys keeps every pass over the schema deterministic: a generator whose
// output, or whose first reported error, depends on map order cannot be checked
// by regenerating it.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
