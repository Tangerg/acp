package main_test

import (
	"bytes"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Label is reachable only through a map. Id is owned by jsonrpc and Failure
// is brought in by the Go manifest. Unrelated has no public caller.
const (
	unrelatedDef = `"Unrelated":{"type":"object","properties":{"~/%":{"type":"integer","default":9007199254740993}}}`
	labelRef     = `{"$ref":"#/$defs/Label"}`
	labelDef     = `"Label":{"type":"string"}`
	failureDef   = `"Failure":{"type":"string"}`
	idNumber     = `{"type":"integer","format":"int64","minimum":-9.223372036854775808e18,"maximum":9223372036854775807}`
	manifest     = `{"plumbing":["Failure"],"bindings":{"Id":{"go":"jsonrpc.ID","shape":"jsonrpc-id","why":"wire identifiers"}}}`
	methods      = `{"version":1,"agentMethods":{"ask":"ask"},"clientMethods":{"update":"update"}}`
	schema       = `{"$defs":{
    "ProtocolVersion":{"type":"integer","format":"uint16","minimum":0,"maximum":65535},
    "ClientRequest":{"properties":{"params":{"$ref":"#/$defs/Question"}}},
    "AgentResponse":{"properties":{"result":{"$ref":"#/$defs/Answer"}}},
    "AgentNotification":{"properties":{"params":{"$ref":"#/$defs/Update"}}},
    "Question":{"type":"object","properties":{"sequence":{"type":"integer","format":"uint64","maximum":18446744073709551615},"labels":{"type":"object","additionalProperties":` + labelRef + `}},"x-method":"ask","x-side":"agent"},
    "Answer":{"type":"string","x-method":"ask","x-side":"agent"},
    "Update":{"type":"string","x-method":"update","x-side":"client"},
    ` + failureDef + `,` + labelDef + `,
    "Id":{"anyOf":[{"type":"null"},` + idNumber + `,{"type":"string"}]},
    ` + unrelatedDef + `
}}`
)

// generatorInputs are the files the baseline module is generated from.
var generatorInputs = map[string]string{
	"schema/schema.json":     schema,
	"schema/manifest.json":   manifest,
	"schema/meta.json":       methods,
	"schema/provenance.json": `{"schema":{"tag":"test"}}`,
}

// A generator is the built command and a module it has generated.
type generator struct {
	tool     string
	baseline string
}

func newGenerator(t *testing.T) generator {
	t.Helper()
	g := generator{tool: filepath.Join(t.TempDir(), "schemagen.exe"), baseline: t.TempDir()}
	//nolint:gosec // G204: the output is this test's private temporary executable.
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", g.tool, ".").CombinedOutput(); err != nil {
		t.Fatalf("build schemagen: %v\n%s", err, output)
	}
	if err := os.Mkdir(filepath.Join(g.baseline, "schema"), 0o700); err != nil {
		t.Fatalf("os.Mkdir: %v", err)
	}
	for path, input := range generatorInputs {
		writeFile(t, g.baseline, path, input)
	}
	if out, err := g.run(t, g.baseline); err != nil {
		t.Fatalf("generate: %v\n%s", err, out)
	}
	return g
}

func (g generator) run(t *testing.T, root string, flags ...string) (string, error) {
	t.Helper()
	args := append([]string{"-root", root}, flags...)
	//nolint:gosec // G204: run the binary newGenerator built against this test's local schema inputs.
	out, err := exec.CommandContext(t.Context(), g.tool, args...).CombinedOutput()
	return string(out), err
}

// module copies the baseline so that a test can edit it.
func (g generator) module(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(g.baseline)); err != nil {
		t.Fatalf("os.CopyFS: %v", err)
	}
	return dir
}

func TestSchemaGenerator(t *testing.T) {
	g := newGenerator(t)
	if out, err := g.run(t, g.baseline, "-check"); err != nil {
		t.Fatalf("check fresh outputs: %v\n%s", err, out)
	}

	var exported []string
	for line := range strings.Lines(string(readFile(t, g.baseline, "schema/exported.txt"))) {
		if !strings.HasPrefix(line, "#") {
			exported = append(exported, strings.TrimSpace(line))
		}
	}
	if want := []string{"Answer", "CurrentProtocolVersion", "Failure", "Label", "ProtocolVersion", "Question", "Update"}; !slices.Equal(exported, want) {
		t.Fatalf("generated public surface = %v, want %v", exported, want)
	}

	t.Run("check reports stale output without rewriting it", func(t *testing.T) {
		dir := g.module(t)
		const path = "methods.gen.go"
		writeFile(t, dir, path, "stale\n")
		if out, err := g.run(t, dir, "-check"); err == nil || !strings.Contains(out, path) {
			t.Fatalf("check stale output: %v\n%s", err, out)
		}
		if got := string(readFile(t, dir, path)); got != "stale\n" {
			t.Fatalf("check rewrote stale output: %q", got)
		}
	})
}

// An input the generator cannot represent stops it before it writes anything.
func TestSchemaGeneratorRefusesWhatItCannotRepresent(t *testing.T) {
	g := newGenerator(t)
	external := filepath.Join(t.TempDir(), "external.json")
	writeFile(t, filepath.Dir(external), filepath.Base(external), `{"type":"string"}`)
	fileURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(external)}).String()
	const schemaPath = "schema/schema.json"
	const manifestPath = "schema/manifest.json"
	// Each known arm refers to an object payload, as in ContentBlock.
	const choice = `"Choice":{"oneOf":[
        {"type":"object","properties":{"kind":{"type":"string","const":"plain"}},"required":["kind"],"allOf":[{"$ref":"#/$defs/PlainData"}]},
        {"type":"object","properties":{"kind":{"type":"string","const":"coded"}},"required":["kind"],"allOf":[{"$ref":"#/$defs/CodedData"}]}
    ]},"PlainData":{"type":"object","properties":{"text":{"type":"string"}}},
       "CodedData":{"type":"object","properties":{"code":{"type":"string"}}}`
	const choiceRef = `{"$ref":"#/$defs/Choice"}`
	const nested = `"Failure":{"type":"object","properties":{"nested":{"type":"array","items":{"type":"array","items":` + choiceRef + `}}}},` + choice
	const rootChoice = `"Failure":{"type":"object","properties":{"entry":` + choiceRef + `}},`
	const plainField = `"kind":{"type":"string","const":"plain"}`
	const catchAll = `"Failure":{"anyOf":[
        {"type":"object","properties":{"mode":{"type":"string","const":"form"}},"required":["mode"]},
        {"title":"Other","type":"object","properties":{"mode":{"type":"string"}},"required":["mode"],
         "not":{"anyOf":[{"type":"object","properties":{"mode":{"type":"string","const":"wrong"}},"required":["mode"]}]}}
    ]}`
	for _, tc := range []struct{ name, path, original, replacement, diagnostic string }{
		{"constraint beside a reference", schemaPath, labelRef, `{"$ref":"#/$defs/Label","type":"string","minLength":2}`, "unimplemented property shape"},
		{"constraint inside allOf", schemaPath, labelRef, `{"allOf":[{"$ref":"#/$defs/Label","minLength":2}]}`, "unimplemented property shape"},
		{"nullable branch has an additional wire type", schemaPath, labelRef, `{"anyOf":[{"$ref":"#/$defs/Label"},{"type":["integer","null"]}]}`, "unimplemented property shape"},
		{"required response field has no representation", schemaPath, `"Answer":{"type":"string"`, `"Answer":{"type":"object","properties":{"current":{"type":"string"}},"required":["renamed"]`, `required property "renamed"`},
		{"default exceeds an exact integer bound", schemaPath, unrelatedDef, `"Unrelated":{"type":"integer","maximum":9007199254740992,"default":9007199254740993}`, "default"},
		{"default at an escaped schema location", schemaPath, unrelatedDef, `"Unrelated":{"type":"object","properties":{"~/%":{"type":"integer","minimum":9007199254740993,"default":9007199254740992}}}`, "default"},
		{"schema refers outside the repository", schemaPath, unrelatedDef, `"Unrelated":{"$ref":"` + fileURI + `"}`, "no URLLoader registered"},
		{"unresolved local reference", schemaPath, labelRef, `{"$ref":"#/$defs/Missing"}`, "Missing"},
		{"duplicate keyword in a definition", schemaPath, labelDef, `"Label":{"type":"number","type":"string"}`, "duplicate object member name"},
		{"unknown keyword in an unused map value", schemaPath, unrelatedDef, `"Unrelated":{"additionalProperties":{"properties":{"~/%":{"futureConstraint":true}}}}`, "#/$defs/Unrelated/additionalProperties/properties/~0~1%"},
		{"unsupported keyword", schemaPath, labelDef, `"Label":{"type":"string","maxLength":3}`, "maxLength"},
		{"wrong peer owns request route", schemaPath, `"ClientRequest"`, `"AgentRequest"`, "Question"},
		{"wrong peer owns response route", schemaPath, `"AgentResponse"`, `"ClientResponse"`, "Answer"},
		{"union inside a nested array", schemaPath, failureDef, nested, "no generated codec"},
		{
			"known union arm would lose its own property", schemaPath, failureDef,
			rootChoice + strings.Replace(choice, plainField, plainField+`,"style":{"type":"string"}`, 1), "properties of its own",
		},
		{
			"known union arm has two payloads", schemaPath, failureDef,
			rootChoice + strings.Replace(choice, `{"$ref":"#/$defs/PlainData"}`, `{"$ref":"#/$defs/PlainData"},{"$ref":"#/$defs/CodedData"}`, 1), "single referenced payload",
		},
		{
			"catch-all cannot discard a scope constraint", schemaPath, failureDef,
			strings.Replace(strings.Replace(catchAll, `"wrong"`, `"form"`, 1), `"title":"Other"`,
				`"title":"Other","anyOf":[{"type":"object","properties":{"sessionId":{"type":"string"}}}]`, 1), "not a single $ref",
		},

		{"catch-all disagrees with the known tag", schemaPath, failureDef, catchAll, "reserves [wrong]"},

		{"binding narrows the signed ID range", schemaPath, idNumber, `{"type":"integer","format":"int64","minimum":1}`, "Id"},
		{"binding excludes empty string IDs", schemaPath, `,{"type":"string"}]}`, `,{"type":"string","minLength":1}]}`, "Id"},
		{"export reaches a hidden map value", manifestPath, `"bindings"`, `"internal":{"Label":"internal"},"bindings"`, "reaches the unexported label"},
		{"binding names a removed definition", manifestPath, `"Id"`, `"Gone"`, "Gone"},
		{"unknown protocol major", "schema/meta.json", `"version":1`, `"version":2`, "only 1 is implemented"},
		{"wire type collides with exported protocol constant", schemaPath, labelDef, labelDef + `,"CurrentProtocolVersion":{"type":"string"}`, "both want the Go name"},
		{"trailing method metadata", "schema/meta.json", methods, methods + "]", "trailing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := g.module(t)
			input := generatorInputs[tc.path]
			if strings.Count(input, tc.original) != 1 {
				t.Fatalf("expected one occurrence of %q in %s", tc.original, tc.path)
			}
			writeFile(t, dir, tc.path, strings.Replace(input, tc.original, tc.replacement, 1))
			out, err := g.run(t, dir)
			if err == nil || !strings.Contains(out, tc.diagnostic) {
				t.Fatalf("generate: %v\n%s\nwant a failure naming %q", err, out, tc.diagnostic)
			}
			for _, path := range []string{"schema.gen.go", "methods.gen.go", "schema/exported.txt"} {
				if !bytes.Equal(readFile(t, dir, path), readFile(t, g.baseline, path)) {
					t.Errorf("rejected inputs changed %s", path)
				}
			}
		})
	}
}

func readFile(t *testing.T, root, path string) []byte {
	t.Helper()
	contents, err := fs.ReadFile(os.DirFS(root), path)
	if err != nil {
		t.Fatalf("fs.ReadFile: %v", err)
	}
	return contents
}

func writeFile(t *testing.T, root, path, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, path), []byte(contents), 0o600); err != nil {
		t.Fatalf("os.WriteFile: %v", err)
	}
}
