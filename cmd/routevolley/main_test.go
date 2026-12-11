package main

import (
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func TestEndError(t *testing.T) {
	if err := endError(store.EndAllReached); err != nil {
		t.Fatalf("all_reached: got %v, want nil", err)
	}
	cases := map[string]string{
		store.EndPrecheckFailed: "cli.end.precheck_failed",
		store.EndTimeout:        "cli.end.timeout",
		store.EndAborted:        "cli.end.aborted",
		store.EndSessionDown:    "cli.end.session_down",
		store.EndError:          "cli.end.error",
		"unknown":               "cli.end.other",
	}
	for reason, want := range cases {
		err := endError(reason)
		if err == nil || i18n.ID(err) != want {
			t.Errorf("%s: got %v (%s), want %s", reason, err, i18n.ID(err), want)
		}
		// the end reason code is shown in both languages
		for _, l := range i18n.Langs {
			if !strings.HasSuffix(i18n.Localize(err, l), reason+")") && !strings.HasSuffix(i18n.Localize(err, l), reason+"）") {
				t.Errorf("%s (%s): %q does not end with the reason", reason, l, i18n.Localize(err, l))
			}
		}
	}
	// The precheck message must not claim that prefixes were unreachable.
	if strings.Contains(endError(store.EndPrecheckFailed).Error(), "not reached") {
		t.Error("precheck_failed message still says prefixes were not reached")
	}
}
