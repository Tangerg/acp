package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/Tangerg/acp/internal/wire"
	ecmascript "github.com/faustbrian/go-ecma-regexp/v2"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A compiledForm owns the constraints before a handler can edit its wire model.
// Pattern matching stays separate because the validator's boolean regexp adapter
// cannot distinguish a mismatch from a resource-limit failure.
type compiledForm struct {
	schema   *jsonschema.Schema
	patterns []formPattern
}

type formPattern struct {
	property   string
	expression *ecmascript.JSONSchemaPattern
}

// Peer-controlled interactive forms need smaller compile and execution budgets
// than general-purpose pattern processing. The wall-time check is cooperative.
const (
	formPatternMaxBytes        = 64 << 10
	formPatternMaxNodes        = 16 << 10
	formPatternMaxDepth        = 64
	formPatternMaxCaptures     = 128
	formPatternMaxClasses      = 256
	formPatternMaxInstructions = 64 << 10
	formPatternMaxSteps        = 1_000_000
	formPatternMaxBacktracks   = 100_000
	formPatternMaxStackDepth   = 4096
	formPatternMaxAllocations  = 200_000
	formPatternTimeout         = 100 * time.Millisecond
)

func newCompiledForm(schema ElicitationSchema) (*compiledForm, error) {
	compiled, patterns, err := schema.validationSchema()
	if err != nil {
		return nil, fmt.Errorf("acp: invalid elicitation schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	compiler.RegisterFormat(&jsonschema.Format{
		Name: string(StringFormatURI),
		Validate: func(value any) error {
			if text, isString := value.(string); isString {
				return wire.ValidateURI(text)
			}
			return nil
		},
	})
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	const resource = "urn:acp:elicitation"
	if addErr := compiler.AddResource(resource, compiled); addErr != nil {
		return nil, fmt.Errorf("acp: invalid elicitation schema: %w", addErr)
	}
	resolved, err := compiler.Compile(resource)
	if err != nil {
		return nil, fmt.Errorf("acp: invalid elicitation schema: %w", err)
	}
	return &compiledForm{schema: resolved, patterns: patterns}, nil
}

// validateResponse holds an accepted answer to the form. Omitted and null content
// both mean that no values were submitted; a present object, including an empty
// one, is subject to the requested schema.
func (f *compiledForm) validateResponse(ctx context.Context, response *CreateElicitationResponse) error {
	action, accepted := response.acceptedAction()
	if !accepted {
		return nil
	}
	if content, present := action.Content.Get(); present {
		return f.validate(ctx, content)
	}
	return nil
}

func (f *compiledForm) validate(ctx context.Context, content map[string]ElicitationContentValue) error {
	instance, err := elicitationContentInstance(content)
	if err != nil {
		return fmt.Errorf("acp: invalid form answer: %w", err)
	}
	if schemaErr := f.schema.Validate(instance); schemaErr != nil {
		return fmt.Errorf("acp: form answer does not match requested schema: %w", schemaErr)
	}
	options := ecmascript.DefaultMatchOptions()
	options.Limits.Steps = formPatternMaxSteps
	options.Limits.Backtracks = formPatternMaxBacktracks
	options.Limits.StackDepth = formPatternMaxStackDepth
	options.Limits.RecursionDepth = formPatternMaxDepth
	options.Limits.Allocations = formPatternMaxAllocations
	options.Limits.WallTime = formPatternTimeout
	for _, pattern := range f.patterns {
		value, present := instance[pattern.property].(string)
		if !present {
			continue
		}
		matched, matchErr := pattern.expression.Match(ctx, value, options)
		if matchErr != nil {
			return fmt.Errorf("acp: evaluating form pattern for %q: %w", pattern.property, matchErr)
		}
		if !matched {
			return fmt.Errorf("acp: form answer %q does not match its declared pattern", pattern.property)
		}
	}
	return nil
}

// The JSON Schema keywords the private projection rewrites.
const (
	keywordProperties = "properties"
	keywordPattern    = "pattern"
	keywordItems      = "items"
	keywordNot        = "not"
	keywordMinLength  = "minLength"
	keywordMaxLength  = "maxLength"
	keywordMinItems   = "minItems"
	keywordMaxItems   = "maxItems"
	keywordOneOf      = "oneOf"
	keywordAnyOf      = "anyOf"
)

func compileFormPattern(pattern string) (*ecmascript.JSONSchemaPattern, error) {
	options := ecmascript.DefaultCompileOptions()
	options.Parse.Limits = ecmascript.ParseLimits{
		PatternBytes:     formPatternMaxBytes,
		ASTDepth:         formPatternMaxDepth,
		Captures:         formPatternMaxCaptures,
		CharacterClasses: formPatternMaxClasses,
		ASTNodes:         formPatternMaxNodes,
	}
	options.Limits.ProgramInstructions = formPatternMaxInstructions
	return ecmascript.CompileJSONSchemaPattern(pattern, options)
}

func (e ElicitationSchema) validationSchema() (map[string]any, []formPattern, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return nil, nil, err
	}
	compiled, err := decodeFormObject(data)
	if err != nil {
		return nil, nil, err
	}
	properties, ok := compiled[keywordProperties].(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("elicitation properties encoded as %T", compiled[keywordProperties])
	}

	var patterns []formPattern
	for _, name := range slices.Sorted(maps.Keys(e.Properties)) {
		object, isObject := properties[name].(map[string]any)
		if !isObject {
			return nil, nil, fmt.Errorf("elicitation property %q encoded as %T", name, properties[name])
		}
		switch property := e.Properties[name].(type) {
		case *ElicitationPropertySchemaOther:
			// A future arm may attach different meanings to familiar keywords.
			properties[name] = true
		case *MultiSelectPropertySchema:
			if _, unknown := property.Items.(*MultiSelectItemsOther); unknown {
				object[keywordItems] = true
			}
		case *StringPropertySchema:
			if pattern, present := object[keywordPattern].(string); present {
				expression, compileErr := compileFormPattern(pattern)
				if compileErr != nil {
					return nil, nil, fmt.Errorf("property %q pattern: %w", name, compileErr)
				}
				patterns = append(patterns, formPattern{property: name, expression: expression})
				delete(object, keywordPattern)
			}
		}
	}
	normalizeFormSchema(compiled)
	return compiled, patterns, nil
}

// normalizeFormSchema rewrites ACP's spelling of a schema into JSON Schema's: ACP
// uses null and omission for the same absent option, whereas JSON Schema requires
// omission. Only this private projection is normalized; metadata and the wire
// model keep their original values.
func normalizeFormSchema(value any) {
	schema, ok := value.(map[string]any)
	if !ok {
		return
	}
	maps.DeleteFunc(schema, func(_ string, option any) bool { return option == nil })
	// Go strings and slices cannot exceed MaxInt. A larger maximum adds no
	// constraint; a larger minimum is unsatisfiable. Compile those meanings
	// before the validator narrows cardinalities to int.
	for _, key := range []string{keywordMinLength, keywordMaxLength, keywordMinItems, keywordMaxItems} {
		bound, isNumber := schema[key].(json.Number)
		if !isNumber {
			continue
		}
		if count, err := bound.Int64(); err == nil && count <= math.MaxInt {
			continue
		}
		delete(schema, key)
		if key == keywordMinLength || key == keywordMinItems {
			schema[keywordNot] = map[string]any{}
		}
	}
	properties, _ := schema[keywordProperties].(map[string]any)
	for _, property := range properties {
		normalizeFormSchema(property)
	}
	normalizeFormSchema(schema[keywordItems])
	for _, key := range []string{keywordOneOf, keywordAnyOf} {
		options, _ := schema[key].([]any)
		for _, option := range options {
			normalizeFormSchema(option)
		}
	}
}

// elicitationContentInstance turns submitted content into the ordinary JSON values
// the validator reads. It encodes through MarshalMapFunc because marshaling the
// interface-valued map directly would encode a typed nil pointer as JSON null,
// bypassing the generated union's invariant that every selected arm contains a
// value.
func elicitationContentInstance(content map[string]ElicitationContentValue) (map[string]any, error) {
	data, err := wire.MarshalMapFunc(content, marshalElicitationContentValue)
	if err != nil {
		return nil, err
	}
	return decodeFormObject(data)
}

// decodeFormObject keeps JSON numbers exact, which schema constraints and answer
// values both need.
func decodeFormObject(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	return object, nil
}
