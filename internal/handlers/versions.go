package handlers

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/domain"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/web"
)

func (s *server) versionView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.VersionByID(id)
	if err != nil {
		return err
	}
	return c.Render("version", fmt.Sprintf("%s version %d", v.Device.Code, v.No), v)
}

func (s *server) versionFile(c *web.Ctx) error { return s.send(c, false) }

func (s *server) backupFile(c *web.Ctx) error { return s.send(c, true) }

func (s *server) release(c *web.Ctx) error {
	return post(c, "/versions/%d", "Released. This version is now the reference.", func(id int64, f *web.Form) error {
		note := f.Text("note", "Note", 500, false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.Release(c.Actor(), id, note)
	})
}

func (s *server) reject(c *web.Ctx) error {
	return post(c, "/versions/%d", "Rejected.", func(id int64, f *web.Form) error {
		note := f.Text("note", "Reason", 500, true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.Reject(c.Actor(), id, note)
	})
}

type comparePage struct {
	F        *web.Form
	Device   domain.Device
	From, To domain.Version
	Cmp      domain.Comparison
	Versions []web.Option
}

func (s *server) compare(c *web.Ctx) error {
	f := filled(c, "from", "to")
	from, to := f.ID("from", "Old version", true), f.ID("to", "New version", true)
	if err := formFault(f); err != nil {
		return err
	}
	var d comparePage
	var err error
	d.F = f
	if d.Device, d.From, d.To, d.Cmp, err = s.svc.CompareVersions(from, to); err != nil {
		return err
	}
	list, err := s.svc.VersionsOf(d.Device.ID)
	if err != nil {
		return err
	}
	for _, v := range list {
		d.Versions = append(d.Versions, web.Option{Value: web.IDString(v.ID), Label: fmt.Sprintf("%d, %s", v.No, v.StatusText())})
	}
	return c.Render("compare", "Compare "+d.Device.Code, d)
}

var resultOptions = []web.Option{
	{Value: "open", Label: "Needs a decision"}, {Value: domain.Same, Label: "Same as the reference"}, {Value: domain.Different, Label: "Differs"},
	{Value: domain.Older, Label: "Another version"}, {Value: domain.First, Label: "Without a reference"},
}

type backupsPage struct {
	F       *web.Form
	Results []web.Option
	Rows    []domain.BackupRow
	Pager   web.Pager
	Export  string
}

func (s *server) backups(c *web.Ctx) ([]domain.BackupRow, error) {
	device, _ := strconv.ParseInt(c.Query("device"), 10, 64) // anything else means all
	return s.svc.Backups(c.Query("result"), device)
}

func (s *server) backupList(c *web.Ctx) error {
	d := backupsPage{F: filled(c, "result", "device"), Results: resultOptions, Export: "/backups/export.csv?" + c.R.URL.RawQuery}
	rows, err := s.backups(c)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("backups", "Backups", d)
}

func (s *server) backupExport(c *web.Ctx) error {
	list, err := s.backups(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, b := range list {
		rows = append(rows, []string{b.Device.Code, stamp(b.At), b.Source, b.By, b.ResultText(), b.StateText(), b.DecidedBy, b.Note, strings.Join(b.Parts, ", ")})
	}
	return c.CSV("backups.csv", []string{"device", "read_at", "source", "by", "result", "state", "decided_by", "note", "different_parts"}, rows)
}

func (s *server) backupView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.BackupByID(id)
	if err != nil {
		return err
	}
	return c.Render("backup", "Backup of "+v.Device.Code, v)
}

func (s *server) adopt(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	note, change := f.Text("note", "Change", 1000, true), f.Text("change", "Change request", 60, false)
	if err := formFault(f); err != nil {
		return err
	}
	v, err := s.svc.Adopt(c.Actor(), id, note, change)
	if err != nil {
		return err
	}
	return c.Redirect(path("/versions/%d", v), "ok", "Taken over. The version waits for its release.")
}

func (s *server) restored(c *web.Ctx) error {
	return s.decide(c, "Noted. The next backup shows whether the reference runs again.", s.svc.MarkRestored)
}

func (s *server) included(c *web.Ctx) error {
	return s.decide(c, "Noted for the work in progress.", s.svc.MarkIncluded)
}

func (s *server) decide(c *web.Ctx, done string, run func(actor string, id int64, note string) error) error {
	return post(c, "/backups/%d", done, func(id int64, f *web.Form) error {
		note := f.Text("note", "Note", 500, true)
		if err := formFault(f); err != nil {
			return err
		}
		return run(c.Actor(), id, note)
	})
}

type apiFile struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Base64 string `json:"base64"`
}

func (s *server) apiBackup(c *web.Ctx) error {
	var in struct {
		Device string    `json:"device"`
		At     time.Time `json:"at"`
		Files  []apiFile `json:"files"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	list := make([]domain.Upload, 0, len(in.Files))
	for _, f := range in.Files {
		u := domain.Upload{Name: f.Name, Data: []byte(f.Text)}
		if f.Base64 != "" {
			if f.Text != "" {
				return fault.Invalid("files", "%s has both text and base64.", f.Name)
			}
			var err error
			if u.Data, err = base64.StdEncoding.DecodeString(f.Base64); err != nil {
				return fault.Invalid("files", "The base64 of %s is wrong.", f.Name)
			}
		}
		list = append(list, u)
	}
	if in.At.IsZero() {
		in.At = time.Now()
	}
	b, err := s.svc.AddBackupFor(c.Actor(), domain.FromAPI, in.Device, in.At, list)
	if err != nil {
		return err
	}
	parts := b.Parts
	if parts == nil {
		parts = []string{}
	}
	return c.JSON(http.StatusCreated, map[string]any{
		"id": b.ID, "result": b.Result, "text": b.ResultText(), "reference": b.ReferenceNo, "equal_to_version": b.VersionNo,
		"changed": b.Changed, "added": b.Added, "removed": b.Removed, "parts": parts,
	})
}

type apiDevice struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	Area       string `json:"area"`
	State      string `json:"state"`
	Text       string `json:"text"`
	Reference  int64  `json:"reference"`
	LastBackup string `json:"last_backup,omitempty"`
	NextBackup string `json:"next_backup,omitempty"`
	CheckedOut string `json:"checked_out_by,omitempty"`
}

func deviceJSON(r domain.DeviceRow) apiDevice {
	return apiDevice{r.Code, r.Name, r.Area, r.State, r.StateText(), r.Ref.No, stamp(r.Last.At), stamp(r.Due), r.Out.By}
}

func (s *server) apiDevices(c *web.Ctx) error {
	rows, err := s.svc.Devices(c.Query("q"), c.Query("state"))
	if err != nil {
		return err
	}
	out := make([]apiDevice, 0, len(rows))
	for _, r := range rows {
		out = append(out, deviceJSON(r))
	}
	return c.JSON(http.StatusOK, out)
}

// apiReference sends the reference, or one of its files with ?file=0.
func (s *server) apiReference(c *web.Ctx) error {
	v, err := s.svc.ReferenceOf(c.Query("device"))
	if err != nil {
		return err
	}
	if n := c.Query("file"); n != "" {
		return s.sendFile(c, false, v.ID, n)
	}
	return c.JSON(http.StatusOK, map[string]any{
		"device": strings.ToUpper(c.Query("device")), "version": v.No, "note": v.Note, "firmware": v.Firmware, "signature": v.Signature,
		"released_by": v.DecidedBy, "released_at": stamp(v.DecidedAt), "files": v.Files,
	})
}

func (s *server) apiStatus(c *web.Ctx) error {
	d, err := s.overview()
	if err != nil {
		return err
	}
	open := make([]apiDevice, 0, len(d.Attention))
	for _, r := range d.Attention {
		open = append(open, deviceJSON(r))
	}
	return c.JSON(http.StatusOK, map[string]any{
		"devices": d.Active, "confirmed": d.Confirmed, "critical_open": d.Critical, "damaged_files": len(d.Settings.Bad),
		"folder_problems": len(d.Problems), "open": open,
	})
}
