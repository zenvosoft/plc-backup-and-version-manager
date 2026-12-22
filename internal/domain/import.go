package domain

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
)

// ImportColumns are the columns of a device list, in the order of the export.
var ImportColumns = []string{"code", "name", "area", "maker", "model", "firmware", "address", "tool", "place", "spare", "critical", "interval_days"}

// ImportDevices adds the devices of a table. Codes that exist are left as they
// are. With one wrong line, nothing is added.
func (s *Service) ImportDevices(actor string, raw []byte) (added, skipped int, err error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return 0, 0, fault.Invalid("file", "This is not a text file in UTF-8. Save it as CSV UTF-8.")
	}
	first, _, _ := bytes.Cut(raw, []byte("\n"))
	r := csv.NewReader(bytes.NewReader(raw))
	r.TrimLeadingSpace, r.FieldsPerRecord = true, -1
	for _, c := range []byte(";\t") {
		if bytes.IndexByte(first, c) >= 0 {
			r.Comma = rune(c)
			break
		}
	}
	rows, err := r.ReadAll()
	if err != nil {
		return 0, 0, fault.Invalid("file", "The table cannot be read: %v", err)
	}
	if len(rows) > 0 && len(rows[0]) == 1 && !slices.Contains(ImportColumns, strings.ToLower(strings.TrimSpace(rows[0][0]))) {
		rows = append([][]string{{"code"}}, rows...) // only codes, one per line
	}
	if len(rows) < 2 {
		return 0, 0, fault.Invalid("file", "The table needs a line with column names and at least one device.")
	}
	if len(rows) > 5001 {
		return 0, 0, fault.Invalid("file", "Load at most 5,000 devices at once.")
	}
	at := map[string]int{}
	for i, h := range rows[0] {
		h = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(h)), " ", "_")
		if slices.Contains(ImportColumns, h) {
			at[h] = i
		}
	}
	if _, ok := at["code"]; !ok {
		return 0, 0, fault.Invalid("file", "There is no column named code.")
	}
	var list []Device
	seen := map[string]bool{}
	for n, row := range rows[1:] {
		get := func(name string) string {
			i, ok := at[name]
			if !ok || i >= len(row) {
				return ""
			}
			v := strings.TrimSpace(row[i])
			for len(v) > 200 {
				_, size := utf8.DecodeLastRuneInString(v)
				v = v[:len(v)-size]
			}
			return v
		}
		d := Device{Code: code(get("code")), Name: get("name"), Area: get("area"), Maker: get("maker"), Model: get("model"), Firmware: get("firmware"), Address: get("address"), Tool: get("tool"), Place: get("place"), Spare: get("spare"), Active: true}
		if d.Critical, err = number(get("critical"), 2, 1, 3); err == nil {
			d.IntervalDays, err = number(get("interval_days"), 30, 0, 3650)
		}
		switch {
		case !validCode(d.Code):
			return 0, 0, fault.Invalid("file", "Line %d: the code %q needs letters, digits, dot, dash or underscore.", n+2, get("code"))
		case seen[d.Code]:
			return 0, 0, fault.Invalid("file", "Line %d: the code %s is there twice.", n+2, d.Code)
		case err != nil:
			return 0, 0, fault.Invalid("file", "Line %d: %v", n+2, err)
		}
		seen[d.Code] = true
		list = append(list, d)
	}
	err = s.db.Update(func(tx *store.Tx) error {
		have := map[string]bool{}
		for _, d := range s.devices.List(tx, nil) {
			have[d.Code] = true
		}
		for _, d := range list {
			if have[d.Code] {
				skipped++
				continue
			}
			if err := s.devices.Insert(tx, &d); err != nil {
				return err
			}
			added++
			if err := s.log.Add(tx, actor, "added from a list", "device", d.ID, d.Label()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return added, skipped, s.makeFolders()
}

func number(s string, fallback, low, high int64) (int64, error) {
	if s == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < low || n > high {
		return 0, fmt.Errorf("%q is not a whole number from %d to %d", s, low, high)
	}
	return n, nil
}
