// Command apigen writes what is the same in every language: the API's
// description in docs/openapi.json, and the types of the TypeScript and Python
// SDKs. They come from the Go SDK's types, which are the wire format, and from
// the addresses in api.go. Run it with `make api` after changing either.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// source are the files that hold the wire format.
var source = []string{"sdk/go/types.go", "sdk/go/webhook.go"}

func main() {
	files, err := generate(".")
	if err == nil {
		for name, text := range files {
			if err = os.WriteFile(name, []byte(text), 0o644); err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "apigen:", err)
		os.Exit(1)
	}
}

// generate returns the text of each file, for the repository at root.
func generate(root string) (map[string]string, error) {
	var paths []string
	for _, s := range source {
		paths = append(paths, filepath.Join(root, s))
	}
	t, err := readTypes(paths)
	if err != nil {
		return nil, err
	}
	api, err := openAPI(t)
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"docs/openapi.json":                          api,
		"sdk/typescript/src/types.ts":                typeScript(t),
		"sdk/python/agentfellows_workspace/types.py": python(t),
	}, nil
}
