package domain

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/files"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
	"zenvosoft.com/plc-backup-and-version-manager/internal/program"
)

// Upload is a file that a person or program sent.
type Upload struct {
	Name string
	Data []byte
}

// cleanName keeps the file name without a path and without odd characters.
func cleanName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`"<>|:*?`, r) {
			return '_'
		}
		return r
	}, name)
	if len(name) > 120 {
		name = name[len(name)-120:]
	}
	if strings.Trim(name, ". ") == "" {
		return "program"
	}
	return name
}

// put stores uploads. The caller holds s.keep for reading until the files are noted.
func (s *Service) put(in []Upload) ([]FileRef, error) {
	if len(in) == 0 {
		return nil, fault.Invalid("file", "Choose the program file.")
	}
	if len(in) > 200 {
		return nil, fault.Invalid("file", "Put more than 200 files into a ZIP archive.")
	}
	var out []FileRef
	seen := map[string]bool{}
	for _, u := range in {
		name := cleanName(u.Name)
		if len(u.Data) == 0 {
			return nil, fault.Invalid("file", "%s is empty.", name)
		}
		if seen[strings.ToLower(name)] {
			return nil, fault.Invalid("file", "Two files are named %s.", name)
		}
		seen[strings.ToLower(name)] = true
		sha, size, err := s.files.Put(bytes.NewReader(u.Data), int64(len(u.Data)))
		if err != nil {
			return nil, storeFault(name, err)
		}
		out = append(out, FileRef{name, sha, size})
	}
	slices.SortFunc(out, func(a, b FileRef) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func storeFault(name string, err error) error {
	if errors.Is(err, files.ErrTooLarge) {
		return fault.Invalid("file", "%s is larger than the limit in the settings.", name)
	}
	return fmt.Errorf("store %s: %w", name, err)
}

func (s *Service) openCheckout(tx *store.Tx, device int64) (Checkout, bool) {
	return s.checkouts.First(tx, func(c Checkout) bool { return c.DeviceID == device && c.Open() })
}

func (s *Service) candidate(tx *store.Tx, device int64) (Version, bool) {
	return s.versions.First(tx, func(v Version) bool { return v.DeviceID == device && v.Status == Candidate })
}

func (s *Service) reference(tx *store.Tx, d Device) Version {
	v, _ := s.versions.Get(tx, d.ReferenceID) // zero without a reference
	return v
}

func (s *Service) lastNo(tx *store.Tx, device int64) int64 {
	n := int64(0)
	for _, v := range s.versions.List(tx, func(v Version) bool { return v.DeviceID == device }) {
		n = max(n, v.No)
	}
	return n
}

// CheckOut notes that a person works on the program, so that nobody else does.
func (s *Service) CheckOut(actor string, id int64, why string, until time.Time) error {
	if !until.IsZero() && until.Before(time.Now()) {
		return fault.Invalid("until", "This time is in the past.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if !d.Active {
			return fault.Invalid("", "%s is not in use.", d.Code)
		}
		if c, ok := s.openCheckout(tx, id); ok {
			return fault.Invalid("", "%s has been working on %s since %s: %s", c.By, d.Code, c.CreatedAt.Local().Format("2 Jan 15:04"), c.Why)
		}
		if v, ok := s.candidate(tx, id); ok {
			return fault.Invalid("", "Version %d waits for its release. Release or reject it first.", v.No)
		}
		c := Checkout{DeviceID: id, By: actor, Why: why, Until: until, BaseNo: s.reference(tx, d).No}
		if err := s.checkouts.Insert(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "checked out", "device", id, fmt.Sprintf("version %d: %s", c.BaseNo, why))
	})
}

// GiveBack ends the work without a new version. Only the person who works on
// the program or an engineer can do this.
func (s *Service) GiveBack(actor string, engineer bool, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, ok := s.openCheckout(tx, id)
		if !ok {
			return fault.Invalid("", "Nobody works on this program.")
		}
		if c.By != actor && !engineer {
			return fault.Denied("Only %s or a controls engineer can give the program back.", c.By)
		}
		c.EndedAt, c.EndedBy, c.EndNote = time.Now().UTC(), actor, note
		if err := s.checkouts.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "gave back without a change", "device", id, note)
	})
}

// CheckInData describes a new version.
type CheckInData struct {
	Note, Change, Firmware, Signature string
	Files                             []Upload
}

// CheckIn stores a new version. It becomes the reference when it is released.
func (s *Service) CheckIn(actor string, id int64, in CheckInData) (int64, error) {
	s.keep.RLock()
	defer s.keep.RUnlock()
	refs, err := s.put(in.Files)
	if err != nil {
		return 0, err
	}
	var d Device
	if err := s.db.View(func(tx *store.Tx) error { d, err = s.devices.Get(tx, id); return err }); err != nil {
		return 0, err
	}
	blocks, err := s.blocks(d, refs)
	if err != nil {
		return 0, err
	}
	v := Version{DeviceID: id, Status: Candidate, Files: refs, Print: program.Fingerprint(blocks), Blocks: len(blocks), Note: in.Note, Change: in.Change, Firmware: in.Firmware, Signature: in.Signature, By: actor}
	err = s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if !d.Active {
			return fault.Invalid("", "%s is not in use.", d.Code)
		}
		last := s.lastNo(tx, id)
		c, out := s.openCheckout(tx, id)
		switch {
		case out && c.By != actor:
			return fault.Invalid("", "%s works on %s. Only the same person can check in.", c.By, d.Code)
		case !out && last > 0:
			return fault.Invalid("", "Check the program out first, so that others see that you work on it.")
		}
		if w, ok := s.candidate(tx, id); ok {
			return fault.Invalid("", "Version %d waits for its release. Release or reject it first.", w.No)
		}
		ref := s.reference(tx, d)
		if out && ref.No != c.BaseNo {
			return fault.Invalid("", "Version %d became the reference after you checked out version %d. Give the program back, check it out again and bring your changes in.", ref.No, c.BaseNo)
		}
		if ref.ID != 0 && sameFiles(ref.Files, refs) {
			return fault.Invalid("file", "These files are identical to version %d. Give the program back if you changed nothing.", ref.No)
		}
		v.No, v.BaseNo = last+1, ref.No
		if err := s.versions.Insert(tx, &v); err != nil {
			return err
		}
		if out {
			c.EndedAt, c.EndedBy, c.Version = time.Now().UTC(), actor, v.No
			if err := s.checkouts.Update(tx, &c); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "checked in", "device", id, fmt.Sprintf("version %d: %s", v.No, in.Note))
	})
	return v.ID, err
}

func sameFiles(a, b []FileRef) bool {
	return slices.EqualFunc(a, b, func(x, y FileRef) bool { return x.SHA == y.SHA && x.Name == y.Name })
}

// Release makes a version the reference. An older version can become the
// reference again, for example when a change is taken back.
func (s *Service) Release(actor string, id int64, note string) error {
	var device int64
	err := s.db.Update(func(tx *store.Tx) error {
		v, err := s.versions.Get(tx, id)
		if err != nil {
			return err
		}
		d, err := s.devices.Get(tx, v.DeviceID)
		if err != nil {
			return err
		}
		device = d.ID
		if v.Status != Candidate && v.Status != Superseded {
			return fault.Invalid("", "Version %d is %s and cannot be released.", v.No, strings.ToLower(v.StatusText()))
		}
		if d.TwoPerson && v.Status == Candidate && v.By == actor { // an older version already had its second person
			return fault.Invalid("", "%s needs a second person: you made version %d yourself.", d.Code, v.No)
		}
		if b, ok := s.lastBackup(tx, d.ID); ok && b.Open() && b.Result == Different && b.Print != v.Print {
			return fault.Invalid("", "The last backup shows a change at the machine that nobody has decided about. It would be lost with this release. Decide about the backup of %s first.", b.At.Local().Format("2 Jan 15:04"))
		}
		action := "released"
		if v.Status == Superseded {
			action = "made the reference again"
			if note == "" {
				return fault.Invalid("note", "Enter why the older version becomes the reference again.")
			}
			if w, ok := s.candidate(tx, d.ID); ok {
				return fault.Invalid("", "Version %d waits for its release. Release or reject it first.", w.No)
			}
		}
		if old := s.reference(tx, d); old.ID != 0 {
			old.Status = Superseded
			if err := s.versions.Update(tx, &old); err != nil {
				return err
			}
		}
		v.Status, v.DecidedBy, v.DecidedAt, v.DecideNote = Reference, actor, time.Now().UTC(), note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		d.ReferenceID = v.ID
		if v.Firmware != "" {
			d.Firmware = v.Firmware
		}
		if err := s.devices.Update(tx, &d); err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "device", d.ID, strings.TrimSuffix(fmt.Sprintf("version %d: %s", v.No, note), ": "))
	})
	if err != nil {
		return err
	}
	return s.recompute(device) // the latest backup is compared with the new reference
}

// Reject refuses a version that waits for its release.
func (s *Service) Reject(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versions.Get(tx, id)
		if err != nil {
			return err
		}
		if v.Status != Candidate {
			return fault.Invalid("", "Version %d does not wait for a release.", v.No)
		}
		v.Status, v.DecidedBy, v.DecidedAt, v.DecideNote = Rejected, actor, time.Now().UTC(), note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		// A backup it was made from needs a decision again.
		if b, err := s.backups.Get(tx, v.BackupID); err == nil && b.Decision == Accepted {
			b.Decision, b.DecidedBy, b.DecidedAt, b.Note = "", "", time.Time{}, ""
			if later := s.backups.Count(tx, func(x Backup) bool { return x.DeviceID == b.DeviceID && x.ID > b.ID }); later > 0 {
				b.Decision = Outdated
			}
			if err := s.backups.Update(tx, &b); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "rejected", "device", v.DeviceID, fmt.Sprintf("version %d: %s", v.No, note))
	})
}
