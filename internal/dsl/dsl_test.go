package dsl

import "testing"

func TestYAMLAndSharedDefinitionValidation(t *testing.T) {
	parser := &YAMLParser{}
	compiler := &Compiler{}
	for _, tc := range []struct {
		yaml  string
		parse bool
		valid bool
	}{
		{"id: wf\nname: Demo\ntasks: [{id: a, name: Work, max_retries: 20}]", true, true},
		{"id: wf\nname: Demo\ntasks: [{id: a, name: Work, max_retries: 21}]", true, false},
		{"id: wf\nname: Demo\ntasks: [{id: a, name: Work}, {id: a, name: Duplicate}]", true, false},
		{"id: wf\nname: Demo\ntasks: [{id: a, name: Work, dependencies: [a]}]", true, false},
		{"id: wf\nname: Demo\ntasks: [{id: a, name: Work, typo: true}]", false, false},
		{"id: wf\nname: Demo\n---\nid: other", false, false},
	} {
		def, err := parser.Parse([]byte(tc.yaml))
		if (err == nil) != tc.parse {
			t.Fatalf("parse result for %q: %v", tc.yaml, err)
		}
		if tc.parse {
			_, err := compiler.Compile(def)
			if (err == nil) != tc.valid {
				t.Fatalf("compile result for %q: %v", tc.yaml, err)
			}
		}
	}
}
