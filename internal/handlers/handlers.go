// Package handlers connects the web pages and the API to the domain.
package handlers

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/domain"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/auth"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/web"
)

type server struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	s := &server{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, s.dashboard)

	app.Page("GET /devices", auth.Viewer, s.deviceList)
	app.Page("GET /devices/export.csv", auth.Viewer, s.deviceExport)
	app.Page("GET /devices/new", auth.Supervisor, s.deviceNew)
	app.Page("POST /devices/new", auth.Supervisor, s.deviceSave)
	app.Page("GET /devices/import", auth.Supervisor, s.importForm)
	app.Page("POST /devices/import", auth.Supervisor, s.importSave)
	app.Page("GET /devices/{id}", auth.Viewer, s.deviceView)
	app.Page("GET /devices/{id}/edit", auth.Supervisor, s.deviceEdit)
	app.Page("POST /devices/{id}/edit", auth.Supervisor, s.deviceSave)
	app.Page("GET /devices/{id}/backup", auth.Operator, s.backupForm)
	app.Page("POST /devices/{id}/backup", auth.Operator, s.backupSave)
	app.Page("POST /devices/{id}/checkout", auth.Operator, s.checkOut)
	app.Page("POST /devices/{id}/giveback", auth.Operator, s.giveBack)
	app.Page("GET /devices/{id}/checkin", auth.Operator, s.checkInForm)
	app.Page("POST /devices/{id}/checkin", auth.Operator, s.checkIn)
	app.Page("POST /devices/{id}/battery", auth.Operator, s.battery)
	app.Page("GET /devices/{id}/restore", auth.Viewer, s.restoreSheet)
	app.Page("POST /devices/{id}/restore", auth.Operator, s.restoreTest)
	app.Page("GET /devices/{id}/kit.zip", auth.Operator, s.kit)

	app.Page("GET /versions/{id}", auth.Viewer, s.versionView)
	app.Page("GET /versions/{id}/file", auth.Operator, s.versionFile)
	app.Page("POST /versions/{id}/release", auth.Supervisor, s.release)
	app.Page("POST /versions/{id}/reject", auth.Supervisor, s.reject)
	app.Page("GET /compare", auth.Viewer, s.compare)

	app.Page("GET /backups", auth.Viewer, s.backupList)
	app.Page("GET /backups/export.csv", auth.Viewer, s.backupExport)
	app.Page("GET /backups/{id}", auth.Viewer, s.backupView)
	app.Page("GET /backups/{id}/file", auth.Operator, s.backupFile)
	app.Page("POST /backups/{id}/adopt", auth.Supervisor, s.adopt)
	app.Page("POST /backups/{id}/restored", auth.Supervisor, s.restored)
	app.Page("POST /backups/{id}/included", auth.Supervisor, s.included)

	app.Page("GET /folder", auth.Operator, s.folder)
	app.Page("POST /folder", auth.Operator, s.folderScan)
	app.Page("GET /reports", auth.Viewer, s.reports)
	app.Page("GET /reports/export.csv", auth.Viewer, s.reportExport)
	app.Page("GET /settings", auth.Supervisor, s.settingsForm)
	app.Page("POST /settings", auth.Supervisor, s.settingsSave)
	app.Page("POST /settings/check", auth.Supervisor, s.checkFiles)

	app.API("POST /api/v1/backups", auth.Operator, s.apiBackup)
	app.API("GET /api/v1/devices", auth.Viewer, s.apiDevices)
	app.API("GET /api/v1/reference", auth.Operator, s.apiReference)
	app.API("GET /api/v1/status", auth.Viewer, s.apiStatus)
}

func formFault(f *web.Form) error {
	if f.OK() {
		return nil
	}
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func path(format string, id int64) string { return fmt.Sprintf(format, id) }

func whole(n int64) string { return strconv.FormatInt(n, 10) }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func filled(c *web.Ctx, names ...string) *web.Form {
	v := map[string]string{}
	for _, n := range names {
		v[n] = c.Query(n)
	}
	return web.NewForm(v)
}

// uploads reads the chosen files and the pasted text of a form.
func uploads(c *web.Ctx, f *web.Form) ([]domain.Upload, error) {
	var out []domain.Upload
	if m := c.R.MultipartForm; m != nil {
		for _, h := range m.File["file"] {
			r, err := h.Open()
			if err != nil {
				return nil, err
			}
			raw, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				return nil, err
			}
			out = append(out, domain.Upload{Name: h.Filename, Data: raw})
		}
	}
	if text := f.Values.Get("text"); strings.TrimSpace(text) != "" {
		name := f.Text("text_name", "Name of the pasted source", 100, false)
		if name == "" {
			name = "program.txt"
		}
		out = append(out, domain.Upload{Name: name, Data: []byte(text)})
	}
	return out, nil
}

// send answers with file ?n= of a version or backup, counted from 0.
func (s *server) send(c *web.Ctx, backup bool) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	return s.sendFile(c, backup, id, c.Query("n"))
}

func (s *server) sendFile(c *web.Ctx, backup bool, id int64, n string) error {
	i, err := strconv.Atoi(n)
	if err != nil {
		return store.ErrNotFound
	}
	ref, file, err := s.svc.OpenFile(c.Actor(), backup, id, i)
	if err != nil {
		return err
	}
	defer file.Close()
	attachment(c.W, ref.Name, ref.Size)
	_, _ = io.Copy(c.W, file) // the receiver sees a short file by the length
	return nil
}

func attachment(w http.ResponseWriter, name string, size int64) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if size > 0 {
		w.Header().Set("Content-Length", whole(size))
	}
}

type dashboardPage struct {
	Active, Confirmed, Critical int
	Share                       float64
	Attention                   []domain.DeviceRow // needs a decision or a backup
	Out                         []domain.DeviceRow // somebody works on it
	Waiting                     []domain.DeviceRow // version waits for a release
	Dates                       []domain.DeviceRow // battery or restore test
	States                      []stateCount
	Events                      []domain.Event
	Settings                    domain.Settings
	Problems                    []domain.FolderProblem
}

type stateCount struct {
	State, Text, Kind string
	Count             int
}

func (s *server) overview() (dashboardPage, error) {
	var d dashboardPage
	rows, err := s.svc.Devices("", "")
	if err != nil {
		return d, err
	}
	at := map[string]int{}
	for _, r := range rows {
		if r.State == domain.Retired {
			continue
		}
		d.Active++
		i, ok := at[r.State]
		if !ok {
			i = len(d.States)
			at[r.State] = i
			d.States = append(d.States, stateCount{State: r.State, Text: r.StateText(), Kind: r.StateKind()})
		}
		d.States[i].Count++
		if r.State == domain.Confirmed {
			d.Confirmed++
		} else {
			d.Attention = append(d.Attention, r)
			if r.Critical == 1 {
				d.Critical++
			}
		}
		if r.Out.Open() {
			d.Out = append(d.Out, r)
		}
		if r.Candidate.ID != 0 {
			d.Waiting = append(d.Waiting, r)
		}
		if r.BatterySoon() || r.TestSoon() {
			d.Dates = append(d.Dates, r)
		}
	}
	if d.Active > 0 {
		d.Share = float64(d.Confirmed) / float64(d.Active) * 100
	}
	if d.Settings, err = s.svc.Settings(); err != nil {
		return d, err
	}
	_, d.Problems = s.svc.Folder()
	return d, nil
}

func (s *server) dashboard(c *web.Ctx) error {
	d, err := s.overview()
	if err != nil {
		return err
	}
	if d.Events, err = s.svc.Recent(12); err != nil {
		return err
	}
	return c.Render("dashboard", "Dashboard", d)
}

type folderPage struct {
	Dir      string
	Problems []domain.FolderProblem
	Settings domain.Settings
}

func (s *server) folder(c *web.Ctx) error {
	var d folderPage
	var err error
	d.Dir, d.Problems = s.svc.Folder()
	if d.Settings, err = s.svc.Settings(); err != nil {
		return err
	}
	return c.Render("folder", "Backup folder", d)
}

func (s *server) folderScan(c *web.Ctx) error {
	n, err := s.svc.ScanFolder(5 * time.Second)
	if err != nil {
		return err
	}
	return c.Redirect("/folder", "ok", fmt.Sprintf("%d files taken over.", n))
}

type reportPage struct {
	F      *web.Form
	Rows   []domain.ReportRow
	Sum    domain.ReportRow
	Pager  web.Pager
	Export string
}

// period reads from and to, both included; the default is the last 90 days.
func period(c *web.Ctx) (f *web.Form, from, to time.Time) {
	f = filled(c, "from", "to")
	from, to = f.Date("from", "From", false), f.Date("to", "To", false)
	if to.IsZero() {
		y, m, d := time.Now().Date()
		to = time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -89)
	}
	if to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(to))
	return f, from, to.AddDate(0, 0, 1)
}

func (s *server) reports(c *web.Ctx) error {
	f, from, to := period(c)
	d := reportPage{F: f, Export: "/reports/export.csv?" + c.R.URL.RawQuery}
	rows, err := s.svc.Report(from, to)
	if err != nil {
		return err
	}
	same := 0.0
	for _, r := range rows {
		d.Sum.Backups += r.Backups
		d.Sum.Deviations += r.Deviations
		d.Sum.Versions += r.Versions
		d.Sum.Unplanned += r.Unplanned
		same += r.Confirmed * float64(r.Backups)
	}
	if d.Sum.Backups > 0 {
		d.Sum.Confirmed = same / float64(d.Sum.Backups)
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 100)
	return c.Render("reports", "Reports", d)
}

func (s *server) reportExport(c *web.Ctx) error {
	_, from, to := period(c)
	list, err := s.svc.Report(from, to)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		rows = append(rows, []string{r.Device.Code, r.Device.Name, r.Device.Area, r.Device.StateText(), strconv.Itoa(r.Backups), fmt.Sprintf("%.1f", r.Confirmed), strconv.Itoa(r.Deviations), strconv.Itoa(r.Versions), strconv.Itoa(r.Unplanned), fmt.Sprintf("%.1f", r.Work)})
	}
	return c.CSV("program-report.csv", []string{"device", "name", "area", "state_now", "backups", "confirmed_percent", "deviations", "versions", "versions_from_backups", "average_hours_checked_out"}, rows)
}

type settingsPage struct {
	F        *web.Form
	Settings domain.Settings
}

func (s *server) settingsForm(c *web.Ctx) error {
	x, err := s.svc.Settings()
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"max_file_mb": whole(x.MaxFileMB), "keep_days": whole(x.KeepDays), "soon_days": whole(x.SoonDays)})
	return c.Render("settings", "Settings", settingsPage{f, x})
}

func (s *server) settingsSave(c *web.Ctx) error {
	f := c.Form()
	size, keep, soon := f.Int("max_file_mb", "Largest file", 1, 20480, true), f.Int("keep_days", "Days", 1, 3650, true), f.Int("soon_days", "Days ahead", 0, 365, true)
	if f.OK() {
		err := s.svc.SaveSettings(c.Actor(), size, keep, soon)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	x, err := s.svc.Settings()
	if err != nil {
		return err
	}
	return c.RenderInvalid("settings", "Settings", settingsPage{f, x})
}

func (s *server) checkFiles(c *web.Ctx) error {
	x, err := s.svc.CheckFiles(c.Actor())
	if err != nil {
		return err
	}
	if len(x.Bad) > 0 {
		return c.Redirect("/settings", "error", fmt.Sprintf("%d of %d files checked have a problem.", len(x.Bad), x.Checked))
	}
	return c.Redirect("/settings", "ok", fmt.Sprintf("%d files checked, all intact.", x.Checked))
}
