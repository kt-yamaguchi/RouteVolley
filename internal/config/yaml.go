package config

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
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
			return i18n.New("err.config.yaml_tab", "line", i+1)
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return i18n.New("err.config.yaml", "err", err)
	}
	return nil
}
