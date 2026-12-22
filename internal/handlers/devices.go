package handlers

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/domain"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/auth"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/web"
)

var stateOptions = func() []web.Option {
	var out []web.Option
	for _, x := range []string{domain.Deviates, domain.NoBackup, domain.NoReference, domain.Unconfirmed, domain.Overdue, domain.Confirmed, domain.Retired} {
		out = append(out, web.Option{Value: x, Label: domain.StateText(x)})
	}
	return append(out, web.Option{Value: "out", Label: "Checked out"})
}()

type devicesPage struct {
	F      *web.Form
	States []web.Option
	Rows   []domain.DeviceRow
	Total  int
	Pager  web.Pager
	Export string
}

func (s *server) deviceList(c *web.Ctx) error {
	d := devicesPage{F: filled(c, "q", "state"), States: stateOptions, Export: "/devices/export.csv?" + c.R.URL.RawQuery}
	rows, err := s.svc.Devices(c.Query("q"), c.Query("state"))
	if err != nil {
		return err
	}
	d.Total = len(rows)
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("devices", "Devices", d)
}

func (s *server) deviceExport(c *web.Ctx) error {
	list, err := s.svc.Devices(c.Query("q"), c.Query("state"))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, d := range list {
		rows = append(rows, []string{d.Code, d.Name, d.Area, d.Maker, d.Model, d.Firmware, d.Address, d.Tool, d.Place, d.Spare, whole(d.Critical), whole(d.IntervalDays), d.StateText(), whole(d.Ref.No), stamp(d.Last.At), stamp(d.Due), stamp(d.Battery), stamp(d.TestDue)})
	}
	header := append(append([]string{}, domain.ImportColumns...), "state", "reference", "last_backup", "next_backup", "battery_due", "restore_test_due")
	return c.CSV("devices.csv", header, rows)
}

var criticals = []web.Option{{Value: "1", Label: "Plant stops"}, {Value: "2", Label: "Line stops"}, {Value: "3", Label: "Minor"}}

type deviceForm struct {
	F                   *web.Form
	Title, Action, Back string
	Criticals           []web.Option
}

func deviceData(f *web.Form, id int64) deviceForm {
	d := deviceForm{f, "Add device", "/devices/new", "/devices", criticals}
	if id != 0 {
		d.Title, d.Action, d.Back = "Edit device", path("/devices/%d/edit", id), path("/devices/%d", id)
	}
	return d
}

func (s *server) deviceNew(c *web.Ctx) error {
	d := deviceData(web.NewForm(map[string]string{"active": "on", "critical": "2", "interval_days": "30", "battery_months": "0", "test_months": "12", "two_person": "on"}), 0)
	return c.Render("device_form", d.Title, d)
}

func (s *server) deviceEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	x, err := s.svc.DeviceByID(id)
	if err != nil {
		return err
	}
	d := deviceData(web.NewForm(map[string]string{
		"code": x.Code, "name": x.Name, "area": x.Area, "maker": x.Maker, "model": x.Model, "firmware": x.Firmware, "address": x.Address,
		"tool": x.Tool, "place": x.Place, "spare": x.Spare, "contact": x.Contact, "notes": x.Notes, "critical": whole(x.Critical),
		"interval_days": whole(x.IntervalDays), "two_person": web.Checked(x.TwoPerson), "values": web.Checked(x.Values), "ignore": x.Ignore,
		"battery_months": whole(x.BatteryMonths), "battery_at": web.FormatDate(x.BatteryAt), "test_months": whole(x.TestMonths), "active": web.Checked(x.Active),
	}), id)
	return c.Render("device_form", d.Title, d)
}

func (s *server) deviceSave(c *web.Ctx) error {
	var id int64
	var err error
	if c.R.PathValue("id") != "" {
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	critical, _ := strconv.ParseInt(f.Choice("critical", "Importance", criticals, true), 10, 64) // Choice allows only numbers
	in := domain.Device{
		Code: f.Text("code", "Code", 40, true), Name: f.Text("name", "Name", 100, false), Area: f.Text("area", "Area", 60, false),
		Maker: f.Text("maker", "Maker", 60, false), Model: f.Text("model", "Model", 100, false), Firmware: f.Text("firmware", "Firmware", 40, false),
		Address: f.Text("address", "Address", 100, false), Tool: f.Text("tool", "Engineering software", 100, false), Place: f.Text("place", "Cabinet", 100, false),
		Spare: f.Text("spare", "Spare part", 200, false), Contact: f.Text("contact", "Contact", 200, false), Notes: f.Text("notes", "Steps", 4000, false),
		Critical: critical, IntervalDays: f.Int("interval_days", "Backup interval", 0, 3650, true), TwoPerson: f.Bool("two_person"), Values: f.Bool("values"),
		Ignore: f.Text("ignore", "Text to ignore", 2000, false), BatteryMonths: f.Int("battery_months", "Battery interval", 0, 240, false),
		BatteryAt: f.Date("battery_at", "Battery changed", false), TestMonths: f.Int("test_months", "Test interval", 0, 240, false), Active: f.Bool("active"),
	}
	d := deviceData(f, id)
	if f.OK() {
		if id, err = s.svc.SaveDevice(c.Actor(), id, in); err == nil {
			return c.Redirect(path("/devices/%d", id), "ok", "Device saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("device_form", d.Title, d)
}

type importPage struct {
	F       *web.Form
	Columns []string
}

func (s *server) importForm(c *web.Ctx) error {
	return c.Render("import", "Load a device list", importPage{web.NewForm(nil), domain.ImportColumns})
}

func (s *server) importSave(c *web.Ctx) error {
	f := c.Form()
	raw := []byte(f.Values.Get("text"))
	if strings.TrimSpace(string(raw)) == "" {
		var err error
		if raw, err = c.Upload("file"); err != nil && !f.Absorb(err) {
			return err
		}
	}
	if f.OK() {
		added, skipped, err := s.svc.ImportDevices(c.Actor(), raw)
		if err == nil {
			return c.Redirect("/devices", "ok", fmt.Sprintf("%d devices added, %d were already there.", added, skipped))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("import", "Load a device list", importPage{f, domain.ImportColumns})
}

type devicePage struct {
	domain.DeviceView
	Older string // link to the comparison of the last two versions
	Mine  bool
	Today string
	More  int // backups that are not shown
}

func (s *server) deviceView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.DeviceByID(id)
	if err != nil {
		return err
	}
	d := devicePage{DeviceView: v, Today: web.FormatDate(time.Now())}
	d.Mine = v.Out.By == c.Actor() || c.User.Can(auth.Supervisor)
	if len(v.Versions) > 1 {
		d.Older = fmt.Sprintf("/compare?from=%d&to=%d", v.Versions[1].ID, v.Versions[0].ID)
	}
	if n := len(v.Backups); n > 10 {
		d.Backups, d.More = v.Backups[:10], n-10
	}
	d.History = d.History[:min(len(d.History), 30)]
	return c.Render("device", v.Code, d)
}

type fileForm struct {
	F      *web.Form
	Device domain.DeviceView
}

func (s *server) backupForm(c *web.Ctx) error {
	return s.fileForm(c, "backup_form", "Store a backup", web.NewForm(map[string]string{"at": web.FormatDateTime(time.Now())}))
}

func (s *server) checkInForm(c *web.Ctx) error {
	return s.fileForm(c, "checkin_form", "Check in a version", web.NewForm(nil))
}

func (s *server) fileForm(c *web.Ctx, page, title string, f *web.Form) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.DeviceByID(id)
	if err != nil {
		return err
	}
	if !f.OK() {
		return c.RenderInvalid(page, title, fileForm{f, v})
	}
	return c.Render(page, title, fileForm{f, v})
}

func (s *server) backupSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at := f.DateTime("at", "Time", false)
	if at.IsZero() || web.FormatDateTime(at) == web.FormatDateTime(time.Now()) {
		at = time.Now() // the form knows minutes only
	}
	list, err := uploads(c, f)
	if err != nil {
		return err
	}
	if f.OK() {
		b, err := s.svc.AddBackup(c.Actor(), domain.FromUpload, id, at, list)
		if err == nil {
			return c.Redirect(path("/backups/%d", b.ID), "ok", b.ResultText()+".")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return s.fileForm(c, "backup_form", "Store a backup", f)
}

func (s *server) checkIn(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	in := domain.CheckInData{Note: f.Text("note", "Change", 1000, true), Change: f.Text("change", "Change request", 60, false), Firmware: f.Text("firmware", "Firmware", 40, false), Signature: f.Text("signature", "Signature", 100, false)}
	if in.Files, err = uploads(c, f); err != nil {
		return err
	}
	if f.OK() {
		v, err := s.svc.CheckIn(c.Actor(), id, in)
		if err == nil {
			return c.Redirect(path("/versions/%d", v), "ok", "Checked in. The version waits for its release.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return s.fileForm(c, "checkin_form", "Check in a version", f)
}

// post runs a small form of a device, version or backup and goes back to it.
func post(c *web.Ctx, back, done string, run func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := run(id, c.Form()); err != nil {
		return err
	}
	return c.Redirect(path(back, id), "ok", done)
}

func (s *server) checkOut(c *web.Ctx) error {
	return post(c, "/devices/%d", "Checked out. Others now see that you work on it.", func(id int64, f *web.Form) error {
		why, until := f.Text("why", "Reason", 300, true), f.DateTime("until", "Until", false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.CheckOut(c.Actor(), id, why, until)
	})
}

func (s *server) giveBack(c *web.Ctx) error {
	return post(c, "/devices/%d", "Given back without a change.", func(id int64, f *web.Form) error {
		note := f.Text("note", "Note", 300, false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.GiveBack(c.Actor(), c.User.Can(auth.Supervisor), id, note)
	})
}

func (s *server) battery(c *web.Ctx) error {
	return post(c, "/devices/%d", "Battery change noted.", func(id int64, f *web.Form) error {
		day := f.Date("day", "Day", true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.ChangeBattery(c.Actor(), id, day)
	})
}

var testPlaces = []web.Option{{Value: "Spare part", Label: "Spare part"}, {Value: "Simulation", Label: "Simulation"}, {Value: "The machine", Label: "The machine"}}

type restorePage struct {
	domain.DeviceView
	F      *web.Form
	Places []web.Option
	Files  []domain.FileRef
	Now    time.Time
}

func (s *server) restoreSheet(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.DeviceByID(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"day": web.FormatDate(time.Now()), "passed": "on", "where": "Spare part"})
	return c.Render("restore", "Restore "+v.Code, restorePage{v, f, testPlaces, v.Ref.Files, time.Now()})
}

func (s *server) restoreTest(c *web.Ctx) error {
	return post(c, "/devices/%d/restore", "Restore test recorded.", func(id int64, f *web.Form) error {
		in := domain.RestoreTest{Day: f.Date("day", "Day", true), Passed: f.Bool("passed"), Where: f.Choice("where", "Where", testPlaces, true), Minutes: f.Int("minutes", "Minutes", 1, 10000, true), Note: f.Text("note", "Note", 1000, false)}
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.AddTest(c.Actor(), id, in)
	})
}

// kit sends the reference with everything needed to load it.
func (s *server) kit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.DeviceByID(id)
	if err != nil {
		return err
	}
	if v.Ref.ID == 0 {
		return fault.Invalid("", "%s has no reference.", v.Code)
	}
	files := make([]*os.File, 0, len(v.Ref.Files))
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for i := range v.Ref.Files { // everything is checked before the answer starts
		_, f, err := s.svc.OpenFile(c.Actor(), false, v.Ref.ID, i)
		if err != nil {
			return err
		}
		files = append(files, f)
	}
	attachment(c.W, fmt.Sprintf("%s-version-%d.zip", v.Code, v.Ref.No), 0)
	z := zip.NewWriter(c.W)
	w, err := z.Create("RESTORE.txt")
	if err != nil {
		return nil // the connection is gone
	}
	_, _ = io.WriteString(w, restoreText(v))
	for i, f := range files {
		h := &zip.FileHeader{Name: "program/" + v.Ref.Files[i].Name, Method: zip.Deflate, Modified: v.Ref.CreatedAt}
		if w, err = z.CreateHeader(h); err != nil {
			return nil
		}
		if _, err = io.Copy(w, f); err != nil {
			return nil // without its end, the archive shows that it is not complete
		}
	}
	_ = z.Close()
	return nil
}

func restoreText(v domain.DeviceView) string {
	var b strings.Builder
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "%-22s %s\r\n", name+":", value)
		}
	}
	line("Device", v.Label())
	line("Area", v.Area)
	line("Cabinet", v.Place)
	line("Controller", strings.TrimSpace(v.Maker+" "+v.Model))
	line("Firmware", v.Firmware)
	line("Address", v.Address)
	line("Engineering software", v.Tool)
	line("Spare part", v.Spare)
	line("Contact", v.Contact)
	line("Version", fmt.Sprintf("%d, released by %s on %s", v.Ref.No, v.Ref.DecidedBy, v.Ref.DecidedAt.Local().Format("2 Jan 2006 15:04")))
	line("Change", v.Ref.Note)
	line("Signature", v.Ref.Signature)
	b.WriteString("\r\nFiles with SHA-256\r\n")
	for _, f := range v.Ref.Files {
		fmt.Fprintf(&b, "  %s  %s\r\n", f.SHA, f.Name)
	}
	if v.Notes != "" {
		b.WriteString("\r\nSteps\r\n" + strings.ReplaceAll(strings.ReplaceAll(v.Notes, "\r\n", "\n"), "\n", "\r\n") + "\r\n")
	}
	return b.String()
}
