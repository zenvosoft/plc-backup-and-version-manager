package domain

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/files"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/audit"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
	"zenvosoft.com/plc-backup-and-version-manager/internal/program"
)

// Service is the entry point to all operations.
type Service struct {
	db        *store.DB
	log       *audit.Log
	files     *files.Store
	drop      string // folder in which other programs put backups
	settings  *store.Table[Settings, *Settings]
	devices   *store.Table[Device, *Device]
	versions  *store.Table[Version, *Version]
	checkouts *store.Table[Checkout, *Checkout]
	backups   *store.Table[Backup, *Backup]
	tests     *store.Table[RestoreTest, *RestoreTest]

	keep   sync.RWMutex // write lock while files are deleted, read lock between storing a file and noting it
	folder sync.Mutex   // one look into the folder at a time
	mu     sync.Mutex
	failed map[string]string // files in the folder that could not be taken, with the reason
}

// New registers the tables.
func New(db *store.DB, log *audit.Log, fs *files.Store, drop string) *Service {
	return &Service{
		db: db, log: log, files: fs, drop: drop, failed: map[string]string{},
		settings:  store.NewTable[Settings](db, "settings"),
		devices:   store.NewTable[Device](db, "devices"),
		versions:  store.NewTable[Version](db, "versions"),
		checkouts: store.NewTable[Checkout](db, "checkouts"),
		backups:   store.NewTable[Backup](db, "backups"),
		tests:     store.NewTable[RestoreTest](db, "restore_tests"),
	}
}

// Start watches the folder and looks after the stored files.
func (s *Service) Start(ctx context.Context) error {
	if err := os.MkdirAll(s.drop, 0o755); err != nil {
		return fmt.Errorf("create the folder for backups: %w", err)
	}
	if err := s.makeFolders(); err != nil {
		return err
	}
	go func() {
		look, care := time.NewTicker(20*time.Second), time.NewTicker(time.Hour)
		defer look.Stop()
		defer care.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-look.C:
				if _, err := s.ScanFolder(20 * time.Second); err != nil {
					slog.Error("look into the backup folder", "error", err)
				}
			case <-care.C:
				if err := s.care(time.Now()); err != nil {
					slog.Error("care for the stored files", "error", err)
				}
			}
		}
	}()
	return nil
}

// care checks all files once a week and deletes files that are no longer needed.
func (s *Service) care(now time.Time) error {
	cfg, err := s.Settings()
	if err != nil {
		return err
	}
	if _, err := s.Prune(now); err != nil {
		return err
	}
	if now.Sub(cfg.CheckedAt) > 7*24*time.Hour {
		_, err = s.CheckFiles("system")
	}
	return err
}

func (s *Service) config(tx *store.Tx) Settings {
	if c, ok := s.settings.First(tx, nil); ok {
		return c
	}
	return defaults()
}

func (s *Service) putConfig(tx *store.Tx, c *Settings) error {
	if c.ID == 0 {
		return s.settings.Insert(tx, c)
	}
	return s.settings.Update(tx, c)
}

// Settings returns the settings.
func (s *Service) Settings() (Settings, error) {
	var c Settings
	err := s.db.View(func(tx *store.Tx) error { c = s.config(tx); return nil })
	return c, err
}

// SaveSettings changes the settings.
func (s *Service) SaveSettings(actor string, maxFile, keep, soon int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		c := s.config(tx)
		c.MaxFileMB, c.KeepDays, c.SoonDays = maxFile, keep, soon
		if err := s.putConfig(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed settings", "settings", c.ID, fmt.Sprintf("files up to %d MB, unchanged backups kept %d days, announced %d days ahead", maxFile, keep, soon))
	})
}

// SaveDevice adds a device when id is zero and changes it otherwise.
func (s *Service) SaveDevice(actor string, id int64, in Device) (int64, error) {
	in.Code = code(in.Code)
	if !validCode(in.Code) {
		return 0, fault.Invalid("code", "Use letters, digits, dot, dash and underscore. The code is also the name of a folder.")
	}
	if in.Critical < 1 || in.Critical > 3 {
		return 0, fault.Invalid("critical", "Choose how important the device is.")
	}
	in.Ignore = strings.TrimSpace(strings.ReplaceAll(in.Ignore, "\r\n", "\n"))
	if _, err := program.ParseRules(in.Values, in.Ignore); err != nil {
		return 0, fault.Invalid("ignore", "%v", err)
	}
	if in.BatteryMonths > 0 && in.BatteryAt.IsZero() {
		return 0, fault.Invalid("battery_at", "Enter when the battery was changed.")
	}
	if in.BatteryAt.After(time.Now()) {
		return 0, fault.Invalid("battery_at", "This date is in the future.")
	}
	rules := false
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.devices.First(tx, func(d Device) bool { return d.ID != id && d.Code == in.Code }); dup {
			return fault.Invalid("code", "%s already exists.", in.Code)
		}
		if id == 0 {
			in.ReferenceID = 0
			if err := s.devices.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.log.Add(tx, actor, "added", "device", id, in.Label())
		}
		old, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if old.Active && !in.Active {
			if c, ok := s.openCheckout(tx, id); ok {
				return fault.Invalid("active", "%s still works on it.", c.By)
			}
		}
		rules = old.Values != in.Values || old.Ignore != in.Ignore
		in.Meta, in.ReferenceID = old.Meta, old.ReferenceID
		if err := s.devices.Update(tx, &in); err != nil {
			return err
		}
		detail := in.Label()
		if rules {
			detail += ", with other rules for the comparison"
		}
		return s.log.Add(tx, actor, "changed", "device", id, detail)
	})
	if err != nil {
		return id, err
	}
	if rules {
		if err := s.recompute(id); err != nil {
			return id, err
		}
	}
	return id, s.makeFolders()
}

// makeFolders creates a folder for each device in use.
func (s *Service) makeFolders() error {
	var codes []string
	err := s.db.View(func(tx *store.Tx) error {
		for _, d := range s.devices.List(tx, func(d Device) bool { return d.Active }) {
			codes = append(codes, d.Code)
		}
		return nil
	})
	for _, c := range codes {
		err = errors.Join(err, os.MkdirAll(s.dropFolder(c), 0o755))
	}
	return err
}

// recompute compares everything of a device again after its rules changed.
func (s *Service) recompute(id int64) error {
	var d Device
	var versions []Version
	var backups []Backup
	if err := s.db.View(func(tx *store.Tx) error {
		var err error
		d, err = s.devices.Get(tx, id)
		versions = s.versions.List(tx, func(v Version) bool { return v.DeviceID == id })
		backups = s.backups.List(tx, func(b Backup) bool { return b.DeviceID == id && !b.Pruned })
		return err
	}); err != nil {
		return err
	}
	prints := map[int64]string{}
	for _, v := range versions {
		if blocks, err := s.blocks(d, v.Files); err == nil { // a missing file keeps its old fingerprint
			prints[v.ID] = program.Fingerprint(blocks)
		}
	}
	found := map[int64]Backup{}
	for i := range versions {
		if p := prints[versions[i].ID]; p != "" {
			versions[i].Print = p
		}
	}
	for _, b := range backups {
		if !b.Open() && b.ID != backups[len(backups)-1].ID {
			continue // history stays as it was judged at the time
		}
		x := b
		if err := s.judge(d, versions, &x); err == nil {
			if x.Result != Same && b.ReferenceNo != x.ReferenceNo {
				// Judged against an earlier reference. That judgement stays, but
				// it says nothing about the present reference.
				x = b
				if x.Open() {
					x.Decision, x.DecidedBy, x.DecidedAt = Outdated, "system", time.Now().UTC()
				}
			}
			found[b.ID] = x
		}
	}
	return s.db.Update(func(tx *store.Tx) error {
		for vid, p := range prints {
			v, err := s.versions.Get(tx, vid)
			if err != nil {
				return err
			}
			if v.Print == p {
				continue
			}
			v.Print = p
			if err := s.versions.Update(tx, &v); err != nil {
				return err
			}
		}
		for bid, x := range found {
			b, err := s.backups.Get(tx, bid)
			if err != nil {
				return err
			}
			b.Print, b.Result, b.VersionNo, b.ReferenceNo, b.Exact = x.Print, x.Result, x.VersionNo, x.ReferenceNo, x.Exact
			b.Added, b.Removed, b.Changed, b.Parts = x.Added, x.Removed, x.Changed, x.Parts
			b.Decision, b.DecidedBy, b.DecidedAt = x.Decision, x.DecidedBy, x.DecidedAt
			if err := s.backups.Update(tx, &b); err != nil {
				return err
			}
		}
		return nil
	})
}

// blocks reads files and splits them by the rules of the device.
func (s *Service) blocks(d Device, refs []FileRef) ([]program.Block, error) {
	rules, err := program.ParseRules(d.Values, d.Ignore)
	if err != nil {
		return nil, err
	}
	list := make([]program.File, len(refs))
	for i, f := range refs {
		list[i] = program.File{Name: f.Name, Size: f.Size, SHA: f.SHA}
		if f.Size <= program.MaxParse {
			if list[i].Data, err = s.files.Read(f.SHA); err != nil {
				return nil, fmt.Errorf("%s: %w", f.Name, err)
			}
		}
	}
	return program.Blocks(list, rules), nil
}

// ChangeBattery notes a new memory battery.
func (s *Service) ChangeBattery(actor string, id int64, day time.Time) error {
	if day.After(time.Now()) {
		return fault.Invalid("day", "This date is in the future.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if d.BatteryMonths == 0 {
			return fault.Invalid("", "%s has no battery interval.", d.Code)
		}
		if day.Before(d.BatteryAt) {
			return fault.Invalid("day", "The battery was already changed on %s.", d.BatteryAt.Local().Format("2 Jan 2006"))
		}
		d.BatteryAt = day
		if err := s.devices.Update(tx, &d); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed the battery", "device", id, day.Format("2 Jan 2006"))
	})
}

// AddTest records a restore test of the reference.
func (s *Service) AddTest(actor string, id int64, in RestoreTest) error {
	if in.Day.After(time.Now()) {
		return fault.Invalid("day", "This date is in the future.")
	}
	if !in.Passed && in.Note == "" {
		return fault.Invalid("note", "Describe what went wrong.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		v, err := s.versions.Get(tx, d.ReferenceID)
		if err != nil {
			return fault.Invalid("", "%s has no reference that could be restored.", d.Code)
		}
		in.DeviceID, in.VersionNo, in.By = id, v.No, actor
		if err := s.tests.Insert(tx, &in); err != nil {
			return err
		}
		result := "passed"
		if !in.Passed {
			result = "failed"
		}
		return s.log.Add(tx, actor, "tested a restore", "device", id, fmt.Sprintf("version %d %s, %s, %d minutes", v.No, result, in.Where, in.Minutes))
	})
}

// CheckFiles reads every stored file and compares it with its fingerprint.
func (s *Service) CheckFiles(actor string) (Settings, error) {
	type use struct{ sha, where string }
	var uses []use
	err := s.db.View(func(tx *store.Tx) error {
		names := map[int64]string{}
		for _, d := range s.devices.List(tx, nil) {
			names[d.ID] = d.Code
		}
		for _, v := range s.versions.List(tx, nil) {
			for _, f := range v.Files {
				uses = append(uses, use{f.SHA, fmt.Sprintf("%s version %d: %s", names[v.DeviceID], v.No, f.Name)})
			}
		}
		for _, b := range s.backups.List(tx, func(b Backup) bool { return !b.Pruned }) {
			for _, f := range b.Files {
				uses = append(uses, use{f.SHA, fmt.Sprintf("%s backup of %s: %s", names[b.DeviceID], b.At.Local().Format("2 Jan 2006 15:04"), f.Name)})
			}
		}
		return nil
	})
	if err != nil {
		return Settings{}, err
	}
	s.keep.RLock()
	defer s.keep.RUnlock()
	state := map[string]error{}
	var bad []string
	for _, u := range uses {
		if _, done := state[u.sha]; !done {
			state[u.sha] = s.files.Check(u.sha)
		}
		if err := state[u.sha]; err != nil && len(bad) < 200 {
			why := "damaged"
			if errors.Is(err, os.ErrNotExist) {
				why = "missing"
			}
			bad = append(bad, u.where+", "+why)
		}
	}
	var c Settings
	err = s.db.Update(func(tx *store.Tx) error {
		c = s.config(tx)
		c.CheckedAt, c.Checked, c.Bad = time.Now().UTC(), int64(len(state)), bad
		if err := s.putConfig(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "checked the stored files", "settings", c.ID, fmt.Sprintf("%d files, %d problems", len(state), len(bad)))
	})
	return c, err
}

// Prune deletes the files of backups that showed no difference, after the time
// in the settings. The latest backup of a device and all versions stay.
func (s *Service) Prune(now time.Time) (int, error) {
	s.keep.Lock()
	defer s.keep.Unlock()
	drop := map[string]bool{}
	count := 0
	err := s.db.Update(func(tx *store.Tx) error {
		limit := now.AddDate(0, 0, -int(s.config(tx).KeepDays))
		latest := map[int64]int64{}
		all := s.backups.List(tx, nil)
		for _, b := range all {
			latest[b.DeviceID] = b.ID
		}
		used := map[string]bool{}
		for _, v := range s.versions.List(tx, nil) {
			for _, f := range v.Files {
				used[f.SHA] = true
			}
		}
		for _, b := range all {
			old := !b.Pruned && (b.Result == Same || b.Decision == Outdated) && b.CreatedAt.Before(limit) && latest[b.DeviceID] != b.ID
			for _, f := range b.Files {
				if old {
					drop[f.SHA] = true
				} else if !b.Pruned {
					used[f.SHA] = true
				}
			}
			if !old {
				continue
			}
			count++
			b.Pruned = true
			if err := s.backups.Update(tx, &b); err != nil {
				return err
			}
		}
		for sha := range used {
			delete(drop, sha)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for sha := range drop {
		err = errors.Join(err, s.files.Remove(sha))
	}
	return count, err
}
