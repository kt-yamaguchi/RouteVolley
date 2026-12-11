package main

import (
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func TestEndError(t *testing.T) {
	if err := endError(store.EndAllReached); err != nil {
		t.Fatalf("all_reached: got %v, want nil", err)
	}
	cases := map[string]string{
		store.EndPrecheckFailed: "事前チェックでDUTの既存経路を検出したため、計測を開始しませんでした（precheck_failed）",
		store.EndTimeout:        "タイムアウトまでに全プレフィックスに到達しませんでした（timeout）",
		store.EndAborted:        "試験を中止しました（aborted）",
		store.EndSessionDown:    "BGPセッションが切断されたため、試験を終了しました（session_down）",
		store.EndError:          "エラーのため、試験を終了しました（error）",
		"unknown":               "全プレフィックスに到達しませんでした（unknown）",
	}
	for reason, want := range cases {
		err := endError(reason)
		if err == nil || err.Error() != want {
			t.Errorf("%s: got %v, want %q", reason, err, want)
		}
	}
	// The precheck message must not claim that prefixes were unreachable.
	if strings.Contains(endError(store.EndPrecheckFailed).Error(), "到達しませんでした") {
		t.Error("precheck_failed message still says prefixes were not reached")
	}
}
