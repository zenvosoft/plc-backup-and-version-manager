package domain

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/audit"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
	"zenvosoft.com/plc-backup-and-version-manager/internal/program"
)

// States of a device, worst first.
const (
	Deviates    = "deviates"
	NoBackup    = "none"
	NoReference = "noref"
	Unconfirmed = "unconfirmed"
	Overdue     = "overdue"
	Confirmed   = "ok"
	Retired     = "retired"
)

var stateOrder = []string{Deviates, NoBackup, NoReference, Unconfirmed, Overdue, Confirmed, Retired}

// DeviceRow is a device with its state.
type DeviceRow struct {
	Device
	Ref       Version
	Last      Backup
	Out       Checkout
	Candidate Version
	Test      RestoreTest // latest
	Due       time.Time   // next backup, zero without an interval
	Battery   time.Time   // next change
	TestDue   time.Time
	State     string
	Soon      int64
}

// StateKind is the colour of the state.
func (d DeviceRow) StateKind() string {
	switch d.State {
	case Deviates, NoBackup:
		return "bad"
	case Confirmed:
		return "good"
	case Retired:
		return "muted"
	}
	return "warn"
}

// StateText names the state.
func (d DeviceRow) StateText() string { return StateText(d.State) }

// StateText names a state of a device.
func StateText(s string) string {
	switch s {
	case Deviates:
		return "Differs from the reference"
	case NoBackup:
		return "No backup"
	case NoReference:
		return "No reference"
	case Unconfirmed:
		return "Not confirmed"
	case Overdue:
		return "Backup overdue"
	case Confirmed:
		return "Confirmed"
	}
	return "Not in use"
}

// Hint says what to do next.
func (d DeviceRow) Hint() string {
	switch d.State {
	case Deviates:
		s := d.Last.ResultText()
		if d.Out.Open() {
			s += ". " + d.Out.By + " works on it"
		}
		return s
	case NoBackup:
		return "Nothing is stored. If this controller fails, its program is lost."
	case NoReference:
		if d.Candidate.ID != 0 {
			return fmt.Sprintf("Version %d waits for its release", d.Candidate.No)
		}
		return "Take the backup over as the first version"
	case Unconfirmed:
		switch {
		case d.Last.Decision == Accepted && d.Candidate.ID != 0:
			return fmt.Sprintf("Version %d waits for its release", d.Candidate.No)
		case d.Last.Decision == Restored:
			return fmt.Sprintf("Version %d was loaded again. A new backup has to show it", d.Ref.No)
		}
		return fmt.Sprintf("No backup since version %d was released has shown it at the machine", d.Ref.No)
	case Overdue:
		return "Was due on " + d.Due.Local().Format("2 Jan 2006")
	}
	return ""
}

func near(t time.Time, days int64) bool {
	return !t.IsZero() && time.Until(t) < time.Duration(days)*24*time.Hour
}

// BatterySoon and TestSoon report dates that are near or past.
func (d DeviceRow) BatterySoon() bool { return d.Active && near(d.Battery, d.Soon) }

// TestSoon reports whether a restore test is due.
func (d DeviceRow) TestSoon() bool { return d.Active && near(d.TestDue, d.Soon) }

func (s *Service) row(tx *store.Tx, d Device, now time.Time) DeviceRow {
	r := DeviceRow{Device: d, Ref: s.reference(tx, d), Soon: s.config(tx).SoonDays}
	r.Last, _ = s.lastBackup(tx, d.ID)
	r.Out, _ = s.openCheckout(tx, d.ID)
	r.Candidate, _ = s.candidate(tx, d.ID)
	tested := d.CreatedAt
	for _, t := range s.tests.List(tx, func(t RestoreTest) bool { return t.DeviceID == d.ID }) {
		if !t.Day.Before(r.Test.Day) {
			r.Test = t
		}
		if t.Passed && t.Day.After(tested) {
			tested = t.Day
		}
	}
	if d.IntervalDays > 0 {
		from := d.CreatedAt
		if r.Last.ID != 0 {
			from = r.Last.At
		}
		r.Due = from.AddDate(0, 0, int(d.IntervalDays))
	}
	if d.BatteryMonths > 0 {
		r.Battery = d.BatteryAt.AddDate(0, int(d.BatteryMonths), 0)
	}
	if d.TestMonths > 0 {
		r.TestDue = tested.AddDate(0, int(d.TestMonths), 0)
	}
	switch {
	case !d.Active:
		r.State = Retired
	case r.Ref.ID == 0 && r.Last.ID == 0 && r.Candidate.ID == 0:
		r.State = NoBackup
	case r.Ref.ID == 0:
		r.State = NoReference
	case r.Last.Open():
		r.State = Deviates
	case r.Last.Result != Same || r.Last.ReferenceNo != r.Ref.No:
		r.State = Unconfirmed
	case !r.Due.IsZero() && now.After(r.Due):
		r.State = Overdue
	default:
		r.State = Confirmed
	}
	return r
}

// Devices lists devices, the worst state first and then the most important.
func (s *Service) Devices(search, state string) ([]DeviceRow, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	now := time.Now()
	var out []DeviceRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, d := range s.devices.List(tx, func(d Device) bool {
			return strings.Contains(strings.ToLower(strings.Join([]string{d.Code, d.Name, d.Area, d.Maker, d.Model, d.Address}, " ")), search)
		}) {
			r := s.row(tx, d, now)
			if state == "" || r.State == state || (state == "out" && r.Out.Open()) {
				out = append(out, r)
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b DeviceRow) int {
		return cmp.Or(cmp.Compare(slices.Index(stateOrder, a.State), slices.Index(stateOrder, b.State)), cmp.Compare(a.Critical, b.Critical), cmp.Compare(a.Code, b.Code))
	})
	return out, err
}

// DeviceView is everything on the page of a device.
type DeviceView struct {
	DeviceRow
	Versions  []Version
	Backups   []Backup
	Tests     []RestoreTest
	Checkouts []Checkout
	History   []audit.Entry
	Folder    string
}

// DeviceByID loads the page of a device.
func (s *Service) DeviceByID(id int64) (DeviceView, error) {
	var v DeviceView
	err := s.db.View(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		v.DeviceRow = s.row(tx, d, time.Now())
		v.Versions = s.versions.List(tx, func(x Version) bool { return x.DeviceID == id })
		v.Backups = s.backups.List(tx, func(x Backup) bool { return x.DeviceID == id })
		v.Tests = s.tests.List(tx, func(x RestoreTest) bool { return x.DeviceID == id })
		v.Checkouts = s.checkouts.List(tx, func(x Checkout) bool { return x.DeviceID == id })
		v.History = s.log.For(tx, "device", id)
		return nil
	})
	slices.Reverse(v.Versions)
	slices.Reverse(v.Backups)
	slices.Reverse(v.Tests)
	slices.Reverse(v.Checkouts)
	v.Folder = s.dropFolder(v.Code)
	return v, err
}

// VersionView is a version with its device.
type VersionView struct {
	Version
	Device DeviceRow
	Backup Backup // it was made from
	Prev   Version
	Parts  []Part
	Broken string // why the files cannot be read
}

// Part counts the blocks of a kind.
type Part struct {
	Kind  string
	Names []string
}

// Count is the number of blocks.
func (p Part) Count() int { return len(p.Names) }

// VersionByID loads the page of a version.
func (s *Service) VersionByID(id int64) (VersionView, error) {
	var v VersionView
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Version, err = s.versions.Get(tx, id); err != nil {
			return err
		}
		d, err := s.devices.Get(tx, v.DeviceID)
		if err != nil {
			return err
		}
		v.Device = s.row(tx, d, time.Now())
		v.Backup, _ = s.backups.Get(tx, v.BackupID)
		for _, x := range s.versions.List(tx, func(x Version) bool { return x.DeviceID == d.ID && x.No < v.No }) {
			if x.No == v.BaseNo || x.No == v.No-1 && v.Prev.ID == 0 {
				v.Prev = x
			}
		}
		return nil
	})
	if err != nil {
		return v, err
	}
	blocks, err := s.blocks(v.Device.Device, v.Files)
	if err != nil {
		v.Broken = err.Error()
		return v, nil
	}
	for _, b := range blocks {
		i := slices.IndexFunc(v.Parts, func(p Part) bool { return p.Kind == b.Kind })
		if i < 0 {
			i = len(v.Parts)
			v.Parts = append(v.Parts, Part{Kind: b.Kind})
		}
		v.Parts[i].Names = append(v.Parts[i].Names, b.Name)
	}
	slices.SortFunc(v.Parts, func(a, b Part) int { return cmp.Compare(a.Kind, b.Kind) })
	return v, nil
}

// BackupView is a backup with its device.
type BackupView struct {
	Backup
	Device DeviceRow
	Cmp    Comparison
}

// BackupByID loads the page of a backup, with the difference to the reference
// that it was compared with.
func (s *Service) BackupByID(id int64) (BackupView, error) {
	var v BackupView
	var ref Version
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Backup, err = s.backups.Get(tx, id); err != nil {
			return err
		}
		d, err := s.devices.Get(tx, v.DeviceID)
		if err != nil {
			return err
		}
		v.Device = s.row(tx, d, time.Now())
		ref, _ = s.versions.First(tx, func(x Version) bool { return x.DeviceID == d.ID && x.No == v.ReferenceNo })
		return nil
	})
	if err != nil || v.Result == Same || v.Result == First || v.Pruned {
		return v, err
	}
	v.Cmp = s.compare(v.Device.Device, ref.Files, v.Files)
	return v, nil
}

// Comparison is the difference between two states of a program.
type Comparison struct {
	Changes []program.Change
	Same    int // blocks without a difference
	Broken  string
}

func (s *Service) compare(d Device, old, now []FileRef) Comparison {
	var c Comparison
	a, err := s.blocks(d, old)
	if err == nil {
		var b []program.Block
		if b, err = s.blocks(d, now); err == nil {
			c.Changes = program.Compare(a, b)
			c.Same = len(b)
			for _, x := range c.Changes {
				if x.State != program.Removed {
					c.Same--
				}
			}
			return c
		}
	}
	c.Broken = err.Error()
	return c
}

// CompareVersions compares two versions of the same device.
func (s *Service) CompareVersions(from, to int64) (Device, Version, Version, Comparison, error) {
	var d Device
	var a, b Version
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if a, err = s.versions.Get(tx, from); err != nil {
			return err
		}
		if b, err = s.versions.Get(tx, to); err != nil {
			return err
		}
		if a.DeviceID != b.DeviceID {
			return fault.Invalid("", "These versions belong to different devices.")
		}
		d, err = s.devices.Get(tx, a.DeviceID)
		return err
	})
	if err != nil {
		return d, a, b, Comparison{}, err
	}
	return d, a, b, s.compare(d, a.Files, b.Files), nil
}

// VersionsOf lists the versions of a device, newest first.
func (s *Service) VersionsOf(device int64) ([]Version, error) {
	var out []Version
	err := s.db.View(func(tx *store.Tx) error {
		out = s.versions.List(tx, func(v Version) bool { return v.DeviceID == device })
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// OpenFile opens file number i of a version or backup and notes who took it.
func (s *Service) OpenFile(actor string, backup bool, id int64, i int) (FileRef, *os.File, error) {
	var ref FileRef
	err := s.db.Update(func(tx *store.Tx) error {
		var list []FileRef
		var device int64
		what := ""
		if backup {
			b, err := s.backups.Get(tx, id)
			if err != nil {
				return err
			}
			if b.Pruned {
				return fault.Invalid("", "The files of this backup were deleted after the time in the settings.")
			}
			list, device, what = b.Files, b.DeviceID, "backup of "+b.At.Local().Format("2 Jan 2006 15:04")
		} else {
			v, err := s.versions.Get(tx, id)
			if err != nil {
				return err
			}
			list, device, what = v.Files, v.DeviceID, fmt.Sprintf("version %d, %s", v.No, strings.ToLower(v.StatusText()))
		}
		if i < 0 || i >= len(list) {
			return store.ErrNotFound
		}
		ref = list[i]
		return s.log.Add(tx, actor, "downloaded", "device", device, what+": "+ref.Name)
	})
	if err != nil {
		return ref, nil, err
	}
	if err := s.files.Check(ref.SHA); err != nil {
		return ref, nil, fault.Invalid("", "%s cannot be used: %v. Restore the file folder from its backup.", ref.Name, err)
	}
	f, err := s.files.Open(ref.SHA)
	return ref, f, err
}

// ReferenceOf returns the reference of a device by its code.
func (s *Service) ReferenceOf(deviceCode string) (Version, error) {
	id, err := s.DeviceID(deviceCode)
	if err != nil {
		return Version{}, err
	}
	var v Version
	err = s.db.View(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if v = s.reference(tx, d); v.ID == 0 {
			return fault.Invalid("device", "%s has no reference.", d.Code)
		}
		return nil
	})
	return v, err
}

// BackupRow is a backup in a list.
type BackupRow struct {
	Backup
	Device Device
}

// Backups lists backups, newest first. result is a result or "open".
func (s *Service) Backups(result string, device int64) ([]BackupRow, error) {
	var out []BackupRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, b := range s.backups.List(tx, func(b Backup) bool {
			return (device == 0 || b.DeviceID == device) && (result == "" || b.Result == result || (result == "open" && b.Open()))
		}) {
			d, _ := s.devices.Get(tx, b.DeviceID) // devices are never deleted
			out = append(out, BackupRow{b, d})
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// ReportRow is the account of a device for a period.
type ReportRow struct {
	Device     DeviceRow
	Backups    int
	Deviations int // backups with an unexplained difference
	Versions   int
	Unplanned  int     // versions made from a backup, not from a check-out
	Work       float64 // average hours a program was checked out
	Confirmed  float64 // percent of the backups that matched
}

// Report counts from from up to, but not including, to.
func (s *Service) Report(from, to time.Time) ([]ReportRow, error) {
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	var out []ReportRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, d := range s.devices.List(tx, nil) {
			r := ReportRow{Device: s.row(tx, d, time.Now())}
			same := 0
			for _, b := range s.backups.List(tx, func(b Backup) bool { return b.DeviceID == d.ID && in(b.At) }) {
				r.Backups++
				if b.Result == Same {
					same++
				}
				if b.Result == Different || b.Result == Older {
					r.Deviations++
				}
			}
			for _, v := range s.versions.List(tx, func(v Version) bool { return v.DeviceID == d.ID && in(v.CreatedAt) }) {
				r.Versions++
				if v.BackupID != 0 && v.No > 1 {
					r.Unplanned++
				}
			}
			n := 0
			for _, c := range s.checkouts.List(tx, func(c Checkout) bool { return c.DeviceID == d.ID && !c.Open() && in(c.EndedAt) }) {
				r.Work += c.EndedAt.Sub(c.CreatedAt).Hours()
				n++
			}
			if n > 0 {
				r.Work /= float64(n)
			}
			if r.Backups > 0 {
				r.Confirmed = float64(same) / float64(r.Backups) * 100
			}
			if d.Active || r.Backups+r.Versions > 0 {
				out = append(out, r)
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b ReportRow) int {
		return cmp.Or(cmp.Compare(b.Deviations, a.Deviations), cmp.Compare(a.Device.Code, b.Device.Code))
	})
	return out, err
}

// Recent lists the latest entries about devices.
func (s *Service) Recent(limit int) ([]Event, error) {
	var out []Event
	err := s.db.View(func(tx *store.Tx) error {
		for _, e := range s.log.All(tx) {
			if e.Entity != "device" {
				continue
			}
			d, _ := s.devices.Get(tx, e.EntityID) // devices are never deleted
			if out = append(out, Event{e, d.Code}); len(out) == limit {
				break
			}
		}
		return nil
	})
	return out, err
}

// Event is an entry of the audit trail with the code of its device.
type Event struct {
	audit.Entry
	Code string
}
