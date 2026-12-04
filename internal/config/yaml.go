package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// UnmarshalYAML decodes the YAML document in data into v (via yaml tags).
// Keys that do not exist in v are rejected, so that a misspelled key in
// config.yaml is reported instead of being silently ignored.
func UnmarshalYAML(data []byte, v any) error {
	// The library reports a tab in indentation only as "found character that
	// cannot start any token"; say what is wrong instead.
	for i, line := range strings.Split(string(data), "\n") {
		if ws := line[:len(line)-len(strings.TrimLeft(line, " \t"))]; strings.Contains(ws, "\t") {
			return fmt.Errorf("設定ファイルの内容が不正です: %d行目: インデントにタブは使えません", i+1)
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("設定ファイルの内容が不正です: %w", err)
	}
	return nil
}
