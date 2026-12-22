package domain

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
	"zenvosoft.com/plc-backup-and-version-manager/internal/program"
)

// Sources of a backup.
const (
	FromUpload = "upload"
	FromFolder = "folder"
	FromAPI    = "api"
)

// judge compares a backup with the reference and the other versions.
func (s *Service) judge(d Device, versions []Version, b *Backup) error {
	blocks, err := s.blocks(d, b.Files)
	if err != nil {
		return err
	}
	b.Print = program.Fingerprint(blocks)
	b.Result, b.Exact, b.VersionNo, b.ReferenceNo, b.Added, b.Removed, b.Changed, b.Parts = First, false, 0, 0, 0, 0, 0, nil
	var ref Version
	for _, v := range versions {
		if v.ID == d.ReferenceID {
			ref = v
		}
	}
	if ref.ID == 0 {
		return nil
	}
	b.ReferenceNo = ref.No
	if b.Print == ref.Print {
		b.Result, b.VersionNo, b.Exact = Same, ref.No, sameContent(b.Files, ref.Files)
		return nil
	}
	b.Result = Different
	for _, v := range versions { // the newest equal version counts
		if v.Print == b.Print {
			b.Result, b.VersionNo = Older, v.No
		}
	}
	old, err := s.blocks(d, ref.Files)
	if err != nil {
		b.Parts = []string{"The reference cannot be read: " + err.Error()}
		return nil
	}
	for _, c := range program.Compare(old, blocks) {
		switch c.State {
		case program.Added:
			b.Added++
		case program.Removed:
			b.Removed++
		default:
			b.Changed++
		}
		if len(b.Parts) < 30 {
			b.Parts = append(b.Parts, c.Block.Title()+" "+c.State)
		}
	}
	return nil
}

// sameContent compares the bytes; tools often give the same file another name.
func sameContent(a, b []FileRef) bool {
	return slices.EqualFunc(a, b, func(x, y FileRef) bool { return x.SHA == y.SHA })
}

// AddBackup stores what was read from a device and compares it.
func (s *Service) AddBackup(actor, source string, id int64, at time.Time, in []Upload) (Backup, error) {
	s.keep.RLock()
	defer s.keep.RUnlock()
	refs, err := s.put(in)
	if err != nil {
		return Backup{}, err
	}
	return s.note(actor, source, id, at, refs)
}

func (s *Service) note(actor, source string, id int64, at time.Time, refs []FileRef) (Backup, error) {
	b := Backup{DeviceID: id, At: at.UTC(), Source: source, By: actor, Files: refs}
	if at.After(time.Now().Add(5 * time.Minute)) {
		return b, fault.Invalid("at", "This time is in the future.")
	}
	var d Device
	var versions []Version
	load := func(tx *store.Tx) error {
		var err error
		d, err = s.devices.Get(tx, id)
		versions = s.versions.List(tx, func(v Version) bool { return v.DeviceID == id })
		return err
	}
	if err := s.db.View(load); err != nil {
		return b, err
	}
	if err := s.judge(d, versions, &b); err != nil {
		return b, err
	}
	reference := d.ReferenceID
	err := s.db.Update(func(tx *store.Tx) error {
		if err := load(tx); err != nil {
			return err
		}
		if !d.Active {
			return fault.Invalid("", "%s is not in use.", d.Code)
		}
		if d.ReferenceID != reference {
			return store.ErrConflict // released at the same moment; the comparison would be wrong
		}
		earlier := s.backups.List(tx, func(x Backup) bool { return x.DeviceID == id })
		if n := len(earlier); n > 0 && b.At.Before(earlier[n-1].At) {
			return fault.Invalid("at", "There is a later backup of %s from %s.", d.Code, earlier[n-1].At.Local().Format("2 Jan 2006 15:04"))
		}
		for _, x := range earlier {
			if !x.Open() {
				continue
			}
			x.Decision, x.DecidedBy, x.DecidedAt = Outdated, "system", time.Now().UTC()
			if err := s.backups.Update(tx, &x); err != nil {
				return err
			}
		}
		if err := s.backups.Insert(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "stored a backup", "device", id, b.ResultText())
	})
	return b, err
}

// AddBackupFor is AddBackup with the code of the device.
func (s *Service) AddBackupFor(actor, source, deviceCode string, at time.Time, in []Upload) (Backup, error) {
	id, err := s.DeviceID(deviceCode)
	if err != nil {
		return Backup{}, err
	}
	return s.AddBackup(actor, source, id, at, in)
}

// DeviceID finds a device by its code.
func (s *Service) DeviceID(deviceCode string) (int64, error) {
	var id int64
	err := s.db.View(func(tx *store.Tx) error {
		d, ok := s.devices.First(tx, func(d Device) bool { return d.Code == code(deviceCode) })
		if !ok {
			return fault.Invalid("device", "There is no device %q.", deviceCode)
		}
		id = d.ID
		return nil
	})
	return id, err
}

// Adopt makes a version from a backup, for example after a change at night
// that nobody checked in. The version still needs its release.
func (s *Service) Adopt(actor string, id int64, note, change string) (int64, error) {
	var v Version
	err := s.db.Update(func(tx *store.Tx) error {
		b, err := s.backups.Get(tx, id)
		if err != nil {
			return err
		}
		d, err := s.devices.Get(tx, b.DeviceID)
		if err != nil {
			return err
		}
		if !b.Open() {
			return fault.Invalid("", "This backup needs no decision.")
		}
		if b.Result == Older {
			return fault.Invalid("", "This backup is version %d. Make that version the reference again, or load version %d into the machine.", b.VersionNo, b.ReferenceNo)
		}
		if c, ok := s.openCheckout(tx, d.ID); ok {
			return fault.Invalid("", "%s works on %s (%s). The change must go into that work.", c.By, d.Code, c.Why)
		}
		if w, ok := s.candidate(tx, d.ID); ok {
			return fault.Invalid("", "Version %d waits for its release. Release or reject it first.", w.No)
		}
		blocks, err := s.blocks(d, b.Files)
		if err != nil {
			return err
		}
		v = Version{DeviceID: d.ID, No: s.lastNo(tx, d.ID) + 1, Status: Candidate, Files: b.Files, Print: b.Print, Blocks: len(blocks), Note: note, Change: change, By: actor, BaseNo: b.ReferenceNo, BackupID: b.ID}
		if err := s.versions.Insert(tx, &v); err != nil {
			return err
		}
		b.Decision, b.DecidedBy, b.DecidedAt, b.Note = Accepted, actor, time.Now().UTC(), note
		if err := s.backups.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "took over a backup", "device", d.ID, fmt.Sprintf("version %d: %s", v.No, note))
	})
	return v.ID, err
}

// MarkRestored notes that the reference was loaded into the machine again. The
// next backup shows whether that is true.
func (s *Service) MarkRestored(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		b, err := s.backups.Get(tx, id)
		if err != nil {
			return err
		}
		if !b.Open() || b.ReferenceNo == 0 {
			return fault.Invalid("", "There is no reference to load, or this backup needs no decision.")
		}
		b.Decision, b.DecidedBy, b.DecidedAt, b.Note = Restored, actor, time.Now().UTC(), note
		if err := s.backups.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "loaded the reference again", "device", b.DeviceID, fmt.Sprintf("version %d: %s", b.ReferenceNo, note))
	})
}

// MarkIncluded notes that a change found at the machine is brought into the
// work in progress, so that the next release does not remove it.
func (s *Service) MarkIncluded(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		b, err := s.backups.Get(tx, id)
		if err != nil {
			return err
		}
		if !b.Open() {
			return fault.Invalid("", "This backup needs no decision.")
		}
		_, working := s.openCheckout(tx, b.DeviceID)
		if _, waits := s.candidate(tx, b.DeviceID); !working && !waits {
			return fault.Invalid("", "Nobody works on this program. Take the backup over as a version instead.")
		}
		b.Decision, b.DecidedBy, b.DecidedAt, b.Note = Included, actor, time.Now().UTC(), note
		if err := s.backups.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "included a change from the machine", "device", b.DeviceID, note)
	})
}

func (s *Service) lastBackup(tx *store.Tx, device int64) (Backup, bool) {
	list := s.backups.List(tx, func(b Backup) bool { return b.DeviceID == device })
	if len(list) == 0 {
		return Backup{}, false
	}
	return list[len(list)-1], true
}

func (s *Service) dropFolder(deviceCode string) string { return filepath.Join(s.drop, deviceCode) }

// ScanFolder takes the files that other programs have put into the folders of
// the devices. A file is left alone until it has not changed for quiet. After
// it is stored and checked, it is deleted from the folder.
func (s *Service) ScanFolder(quiet time.Duration) (int, error) {
	s.folder.Lock()
	defer s.folder.Unlock()
	type item struct {
		device Device
		path   string
		info   fs.FileInfo
	}
	var devices []Device
	var limit int64
	if err := s.db.View(func(tx *store.Tx) error {
		devices, limit = s.devices.List(tx, nil), s.config(tx).MaxFileMB<<20
		return nil
	}); err != nil {
		return 0, err
	}
	failed := map[string]string{}
	var found []item
	known := map[string]bool{}
	for _, d := range devices {
		known[d.Code] = true
		list, err := os.ReadDir(s.dropFolder(d.Code))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		for _, e := range list {
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(strings.ToLower(e.Name()), ".tmp") {
				continue
			}
			if time.Since(info.ModTime()) >= quiet {
				found = append(found, item{d, filepath.Join(s.dropFolder(d.Code), e.Name()), info})
			}
		}
	}
	if list, err := os.ReadDir(s.drop); err == nil {
		for _, e := range list {
			if !known[code(e.Name())] {
				failed[e.Name()] = "There is no device with this code. Files belong into the folder of a device."
			}
		}
	}
	slices.SortStableFunc(found, func(a, b item) int { return a.info.ModTime().Compare(b.info.ModTime()) })
	taken := 0
	for _, x := range found {
		if err := s.takeFile(x.device, x.path, x.info, limit); err != nil {
			failed[x.device.Code+"/"+x.info.Name()] = err.Error()
			continue
		}
		taken++
	}
	s.mu.Lock()
	s.failed = failed
	s.mu.Unlock()
	return taken, nil
}

func (s *Service) takeFile(d Device, path string, info fs.FileInfo, limit int64) error {
	s.keep.RLock()
	defer s.keep.RUnlock()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	name := cleanName(info.Name())
	sha, size, err := s.files.Put(f, limit)
	f.Close()
	if err != nil {
		return storeFault(name, err)
	}
	now, err := os.Stat(path)
	if err != nil {
		return err
	}
	if size == 0 || size != now.Size() || !now.ModTime().Equal(info.ModTime()) {
		return errors.New("the file is empty or still being written")
	}
	if _, err := s.note("folder", FromFolder, d.ID, info.ModTime(), []FileRef{{name, sha, size}}); err != nil {
		return err
	}
	return os.Remove(path)
}

// FolderProblem is a file that could not be taken.
type FolderProblem struct{ Path, Why string }

// Folder returns the place of the folder and the problems found there.
func (s *Service) Folder() (string, []FolderProblem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []FolderProblem
	for p, why := range s.failed {
		out = append(out, FolderProblem{p, why})
	}
	slices.SortFunc(out, func(a, b FolderProblem) int { return strings.Compare(a.Path, b.Path) })
	dir, err := filepath.Abs(s.drop)
	if err != nil {
		dir = s.drop
	}
	return dir, out
}
