// Package domain manages controllers, the versions of their programs, and the
// backups that show whether a machine still runs what it should run.
package domain

import (
	"fmt"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
)

// Settings hold for the whole application.
type Settings struct {
	store.Meta
	MaxFileMB int64     `json:"max_file_mb"` // for files from the folder; uploads are limited to 10 MB
	KeepDays  int64     `json:"keep_days"`   // files of backups that show no difference
	SoonDays  int64     `json:"soon_days"`   // how early batteries and restore tests are announced
	CheckedAt time.Time `json:"checked_at"`  // last check of the stored files
	Checked   int64     `json:"checked"`     // files looked at
	Bad       []string  `json:"bad"`         // what was wrong
}

func defaults() Settings { return Settings{MaxFileMB: 500, KeepDays: 180, SoonDays: 30} }

// Device is a controller, panel or drive with a program worth keeping.
type Device struct {
	store.Meta
	Code     string `json:"code"`
	Name     string `json:"name"`
	Area     string `json:"area"`
	Maker    string `json:"maker"`
	Model    string `json:"model"`    // order or catalogue number
	Firmware string `json:"firmware"` // needed to restore on a spare part
	Address  string `json:"address"`  // network address, slot
	Tool     string `json:"tool"`     // engineering software and its version
	Place    string `json:"place"`    // cabinet
	Spare    string `json:"spare"`    // where the spare part is
	Contact  string `json:"contact"`
	Notes    string `json:"notes"` // steps to restore

	Critical     int64  `json:"critical"` // 1 = plant stops
	IntervalDays int64  `json:"interval_days"`
	TwoPerson    bool   `json:"two_person"` // a version is released by somebody else than its author
	Values       bool   `json:"values"`     // compare tag values as well
	Ignore       string `json:"ignore"`     // regular expressions, one per line

	BatteryMonths int64     `json:"battery_months"`
	BatteryAt     time.Time `json:"battery_at"`
	TestMonths    int64     `json:"test_months"`
	Active        bool      `json:"active"`

	ReferenceID int64 `json:"reference_id"` // the version that should run
}

// Label is the code with the name.
func (d Device) Label() string { return strings.TrimSpace(d.Code + " " + d.Name) }

// CriticalText names the importance.
func (d Device) CriticalText() string {
	switch d.Critical {
	case 1:
		return "Plant stops"
	case 3:
		return "Minor"
	}
	return "Line stops"
}

// FileRef points to a stored file.
type FileRef struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
	Size int64  `json:"size"`
}

// SizeText prints the size.
func (f FileRef) SizeText() string { return sizeText(f.Size) }

// Short is enough of the fingerprint to compare by eye.
func (f FileRef) Short() string { return f.SHA[:min(12, len(f.SHA))] }

func sizeText(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
}

// States of a version.
const (
	Candidate  = "candidate"  // checked in, waits for the release
	Reference  = "reference"  // should run in the machine
	Superseded = "superseded" // was the reference before
	Rejected   = "rejected"
)

// Version is a state of a program that a person has explained.
type Version struct {
	store.Meta
	DeviceID   int64     `json:"device_id"`
	No         int64     `json:"no"`
	Status     string    `json:"status"`
	Files      []FileRef `json:"files"`
	Print      string    `json:"print"` // fingerprint of what matters
	Blocks     int       `json:"blocks"`
	Note       string    `json:"note"`
	Change     string    `json:"change"`    // number of the change request
	Firmware   string    `json:"firmware"`  // of the controller, for a restore
	Signature  string    `json:"signature"` // checksum shown by the engineering software, such as a safety signature
	By         string    `json:"by"`
	BaseNo     int64     `json:"base_no"`
	BackupID   int64     `json:"backup_id"` // made from this backup
	DecidedBy  string    `json:"decided_by"`
	DecidedAt  time.Time `json:"decided_at"`
	DecideNote string    `json:"decide_note"`
}

// StatusText names the state.
func (v Version) StatusText() string { return StatusText(v.Status) }

// StatusText names a state.
func StatusText(s string) string {
	switch s {
	case Candidate:
		return "Waits for release"
	case Reference:
		return "Reference"
	case Superseded:
		return "Superseded"
	}
	return "Rejected"
}

// StatusKind is the colour of the state.
func (v Version) StatusKind() string {
	switch v.Status {
	case Candidate:
		return "warn"
	case Reference:
		return "good"
	case Rejected:
		return "bad"
	}
	return "muted"
}

// Checkout says that somebody is working on the program of a device.
type Checkout struct {
	store.Meta
	DeviceID int64     `json:"device_id"`
	By       string    `json:"by"`
	Why      string    `json:"why"`
	Until    time.Time `json:"until"`
	BaseNo   int64     `json:"base_no"`
	EndedAt  time.Time `json:"ended_at"`
	EndedBy  string    `json:"ended_by"`
	Version  int64     `json:"version"` // number that was checked in, 0 = given back without a change
	EndNote  string    `json:"end_note"`
}

// Open reports whether the work goes on.
func (c Checkout) Open() bool { return c.ID != 0 && c.EndedAt.IsZero() }

// Late reports whether the work takes longer than announced.
func (c Checkout) Late() bool { return c.Open() && !c.Until.IsZero() && time.Now().After(c.Until) }

// Results of a backup.
const (
	Same      = "same"      // equal to the reference
	First     = "first"     // there is no reference yet
	Older     = "older"     // equal to another version than the reference
	Different = "different" // equal to no version
)

// Decisions about a backup that is not the same as the reference.
const (
	Accepted = "accepted" // became a version
	Restored = "restored" // the reference was loaded into the machine again
	Included = "included" // the change goes into the work in progress
	Outdated = "outdated" // a later backup or a later release took its place
)

// Backup is what was read from a machine at a point in time.
type Backup struct {
	store.Meta
	DeviceID    int64     `json:"device_id"`
	At          time.Time `json:"at"`     // when it was read from the machine
	Source      string    `json:"source"` // upload, folder or api
	By          string    `json:"by"`
	Files       []FileRef `json:"files"`
	Print       string    `json:"print"`
	Result      string    `json:"result"`
	Exact       bool      `json:"exact"` // same byte for byte
	ReferenceNo int64     `json:"reference_no"`
	VersionNo   int64     `json:"version_no"` // equal version
	Added       int       `json:"added"`
	Removed     int       `json:"removed"`
	Changed     int       `json:"changed"`
	Parts       []string  `json:"parts"` // names of the first differing blocks
	Decision    string    `json:"decision"`
	DecidedBy   string    `json:"decided_by"`
	DecidedAt   time.Time `json:"decided_at"`
	Note        string    `json:"note"`
	Pruned      bool      `json:"pruned"` // the files were deleted after the time in the settings
}

// Open reports whether somebody has to decide.
func (b Backup) Open() bool { return b.ID != 0 && b.Result != Same && b.Decision == "" }

// ResultText says how the backup compares with the reference.
func (b Backup) ResultText() string {
	switch b.Result {
	case Same:
		if b.Exact {
			return "Identical to version " + fmt.Sprint(b.ReferenceNo)
		}
		return "Same program as version " + fmt.Sprint(b.ReferenceNo)
	case First:
		return "No reference to compare with"
	case Older:
		return fmt.Sprintf("Is version %d, not the reference %d", b.VersionNo, b.ReferenceNo)
	}
	return fmt.Sprintf("Differs from version %d: %d changed, %d added, %d removed", b.ReferenceNo, b.Changed, b.Added, b.Removed)
}

// Kind is the colour of the result.
func (b Backup) Kind() string {
	switch {
	case b.Result == Same:
		return "good"
	case !b.Open():
		return "muted"
	case b.Result == First:
		return "warn"
	}
	return "bad"
}

// StateText says what happened to a difference.
func (b Backup) StateText() string {
	switch {
	case b.Result == Same:
		return "Confirmed"
	case b.Decision == Accepted:
		return "Taken over as a version"
	case b.Decision == Restored:
		return "Reference loaded again"
	case b.Decision == Included:
		return "Goes into the work in progress"
	case b.Decision == Outdated:
		return "Overtaken by a later backup or release"
	}
	return "Needs a decision"
}

// RestoreTest proves that a stored version can be loaded.
type RestoreTest struct {
	store.Meta
	DeviceID  int64     `json:"device_id"`
	VersionNo int64     `json:"version_no"`
	Day       time.Time `json:"day"`
	Passed    bool      `json:"passed"`
	Where     string    `json:"where"` // spare part, simulation or the machine itself
	Minutes   int64     `json:"minutes"`
	Note      string    `json:"note"`
	By        string    `json:"by"`
}

func code(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// validCode allows what is safe as a folder name on every system.
func validCode(s string) bool {
	if s == "" || len(s) > 40 || s[0] == '.' || s[0] == '_' || s[len(s)-1] == '.' {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	base, _, _ := strings.Cut(s, ".")
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	return !(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9')
}
