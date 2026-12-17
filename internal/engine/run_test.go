package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func TestSettle(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()
	aborted := i18n.M("msg.aborted")
	cases := []struct {
		name       string
		ctx        context.Context
		reason     string        // end reason before settle
		detail     *i18n.Message // detail before settle
		err        error
		wantReason string
		wantDetail string // message ID, or the raw text
	}{
		// measure records the abort and returns ctx.Err(): the detail must
		// stay "aborted", not become "context canceled"
		{"abort while measuring", canceled, store.EndAborted, &aborted, context.Canceled, store.EndAborted, "msg.aborted"},
		{"abort before measuring", canceled, "", nil, context.Canceled, store.EndAborted, "msg.aborted"},
		{"end error", live, "", nil, failErr(store.EndTimeout, errors.New("slow")), store.EndTimeout, "slow"},
		{"plain error", live, "", nil, errors.New("boom"), store.EndError, "boom"},
		{"ended by measure", live, store.EndAllReached, nil, nil, store.EndAllReached, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &runState{meta: &store.Meta{EndReason: c.reason}}
			if c.detail != nil {
				r.setDetail(*c.detail)
			}
			r.settle(c.ctx, c.err)
			if r.meta.EndReason != c.wantReason {
				t.Errorf("reason = %q, want %q", r.meta.EndReason, c.wantReason)
			}
			got := ""
			if m := r.meta.EndDetailMsg; m != nil {
				got = m.ID
				if m.ID == "raw" {
					got, _ = m.Args["text"].(string)
				}
			}
			if got != c.wantDetail {
				t.Errorf("detail = %q (%q), want %q", got, r.meta.EndDetail, c.wantDetail)
			}
		})
	}
}
