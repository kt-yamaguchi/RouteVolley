package store

import (
	"bufio"
	"fmt"
	"io"
	"strconv"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// WritePrefixCSV writes the per-prefix export of design ch.12:
// prefix_id, prefix, probe_addr, first_arrival_us, last_arrival_us, rx_count
// (times relative to T0; empty when not reached).
func WritePrefixCSV(w io.Writer, tbl *routegen.Table, recs []ArrivalRecord) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	if _, err := bw.WriteString("prefix_id,prefix,probe_addr,first_arrival_us,last_arrival_us,rx_count\n"); err != nil {
		return err
	}
	if len(recs) != tbl.Len() {
		return i18n.New("err.store.export_mismatch", "routes", tbl.Len(), "records", len(recs))
	}
	us := func(ns int64) string {
		if ns < 0 {
			return ""
		}
		return strconv.FormatFloat(float64(ns)/1e3, 'f', 3, 64)
	}
	for i, p := range tbl.Prefixes {
		r := recs[i]
		fmt.Fprintf(bw, "%d,%s,%s,%s,%s,%d\n", i, p, p.ProbeAddr(), us(r.FirstNs), us(r.LastNs), r.Count)
	}
	return bw.Flush()
}

// Unreached returns up to limit unreached prefixes.
func Unreached(tbl *routegen.Table, recs []ArrivalRecord, limit int) (list []string, total int) {
	for i, r := range recs {
		if r.FirstNs >= 0 {
			continue
		}
		total++
		if len(list) < limit && i < tbl.Len() {
			list = append(list, tbl.Prefixes[i].String())
		}
	}
	return list, total
}
