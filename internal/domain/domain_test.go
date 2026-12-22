package domain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zenvosoft.com/plc-backup-and-version-manager/internal/files"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/audit"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/fault"
	"zenvosoft.com/plc-backup-and-version-manager/internal/platform/store"
)

type fixture struct {
	*Service
	t   *testing.T
	dir string
}

func start(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fs, err := files.Open(filepath.Join(dir, "files"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, audit.New(db), fs, filepath.Join(dir, "drop"))
	if err := db.Load(); err != nil {
		t.Fatal(err)
	}
	return &fixture{s, t, dir}
}

func (f *fixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) refused(err error, part string) {
	f.t.Helper()
	if x, ok := fault.As(err); !ok || !strings.Contains(x.Message, part) {
		f.t.Fatalf("want a refusal with %q, got %v", part, err)
	}
}

func (f *fixture) device(in Device) int64 {
	f.t.Helper()
	in.Active, in.Critical = true, 1
	id, err := f.SaveDevice("eng", 0, in)
	f.ok(err)
	return id
}

func text(body string) []Upload {
	return []Upload{{"main.scl", []byte("FUNCTION_BLOCK FB1\n" + body + "\nEND_FUNCTION_BLOCK\n")}}
}

func (f *fixture) backup(id int64, body string) Backup {
	f.t.Helper()
	b, err := f.AddBackup("tech", FromUpload, id, time.Now(), text(body))
	f.ok(err)
	return b
}

func (f *fixture) state(id int64, want string) DeviceView {
	f.t.Helper()
	v, err := f.DeviceByID(id)
	f.ok(err)
	if v.State != want {
		f.t.Fatalf("state %s, want %s: %s", v.State, want, v.Hint())
	}
	return v
}

func (f *fixture) first(id int64, body string) int64 {
	f.t.Helper()
	b := f.backup(id, body)
	v, err := f.Adopt("eng", b.ID, "First version", "")
	f.ok(err)
	f.ok(f.Release("eng", v, ""))
	return v
}

func TestLifeOfAProgram(t *testing.T) {
	f := start(t)
	id := f.device(Device{Code: "press-1", TwoPerson: true})
	f.state(id, NoBackup)
	b := f.backup(id, "a := 1;")
	if b.Result != First {
		t.Fatal(b.Result)
	}
	f.state(id, NoReference)
	v1, err := f.Adopt("eng", b.ID, "As found", "")
	f.ok(err)
	f.refused(f.Release("eng", v1, ""), "second person")
	f.ok(f.Release("boss", v1, ""))
	f.state(id, Confirmed) // the backup it was made from shows it

	_, err = f.CheckIn("tech", id, CheckInData{Note: "x", Files: text("a := 2;")})
	f.refused(err, "Check the program out first")
	f.ok(f.CheckOut("tech", id, "Faster", time.Time{}))
	f.refused(f.CheckOut("eng", id, "Other", time.Time{}), "tech has been working")
	_, err = f.CheckIn("eng", id, CheckInData{Note: "x", Files: text("a := 2;")})
	f.refused(err, "tech works on")
	_, err = f.CheckIn("tech", id, CheckInData{Note: "x", Files: text("a := 1;")})
	f.refused(err, "identical")
	v2, err := f.CheckIn("tech", id, CheckInData{Note: "Faster", Firmware: "V2.9", Files: text("a := 2;")})
	f.ok(err)
	f.refused(f.CheckOut("eng", id, "Other", time.Time{}), "waits for its release")
	f.ok(f.Release("eng", v2, "Tested"))
	v := f.state(id, Unconfirmed)
	if v.Ref.No != 2 || v.Firmware != "V2.9" || v.Last.Result != Same || v.Last.ReferenceNo != 1 {
		t.Fatalf("reference %d, firmware %q, %+v", v.Ref.No, v.Firmware, v.Last)
	}
	if b := f.backup(id, "a := 1;"); b.Result != Older || b.VersionNo != 1 || b.Changed != 1 {
		t.Fatalf("%+v", b)
	}
	f.state(id, Deviates)
	if b := f.backup(id, "a := 2;  "); b.Result != Same || b.Exact {
		t.Fatalf("spaces at the end must not count: %+v", b)
	}
	f.state(id, Confirmed)
	f.refused(f.Release("boss", v1, ""), "why")
	f.ok(f.Release("boss", v1, "Version 2 jams"))
	if v := f.state(id, Unconfirmed); v.Ref.No != 1 || v.Versions[0].Status != Superseded {
		t.Fatalf("%+v", v.Versions)
	}
}

func TestChangeAtTheMachine(t *testing.T) {
	f := start(t)
	id := f.device(Device{Code: "OVEN"})
	f.first(id, "a := 1;")
	f.ok(f.CheckOut("tech", id, "New recipe", time.Time{}))
	night := f.backup(id, "a := 1;\nbypass := TRUE;")
	if night.Result != Different || night.Changed != 1 || !strings.Contains(night.Parts[0], "FB1 changed") {
		t.Fatalf("%+v", night)
	}
	_, err := f.Adopt("eng", night.ID, "Bypass", "")
	f.refused(err, "tech works on")
	v2, err := f.CheckIn("tech", id, CheckInData{Note: "Recipe", Files: text("a := 5;")})
	f.ok(err)
	f.refused(f.Release("eng", v2, ""), "would be lost")
	f.ok(f.MarkIncluded("eng", night.ID, "Bypass is not wanted"))
	f.ok(f.Release("eng", v2, ""))

	// A backup that somebody takes over and then rejects needs a decision again.
	b := f.backup(id, "a := 6;")
	v3, err := f.Adopt("eng", b.ID, "Fine tuning", "")
	f.ok(err)
	f.state(id, Unconfirmed)
	f.ok(f.Reject("eng", v3, "Not agreed"))
	f.state(id, Deviates)
	f.ok(f.MarkRestored("eng", b.ID, "Loaded again"))
	f.state(id, Unconfirmed)
	f.refused(f.MarkRestored("eng", b.ID, "Twice"), "needs no decision")
	if x := f.backup(id, "a := 5;"); x.Result != Same || !x.Exact {
		t.Fatalf("%+v", x)
	}
	f.state(id, Confirmed)

	f.refused(f.GiveBack("tech", false, id, ""), "Nobody works")
	f.ok(f.CheckOut("tech", id, "Look", time.Now().Add(time.Hour)))
	f.refused(f.GiveBack("other", false, id, ""), "Only tech")
	f.ok(f.GiveBack("eng", true, id, "Not needed"))
}

func TestRulesAndOlderBackups(t *testing.T) {
	f := start(t)
	id := f.device(Device{Code: "MIX", IntervalDays: 7})
	f.first(id, "a := 1; // 08:15")
	f.backup(id, "a := 1; // 09:30")
	d := f.state(id, Deviates).Device
	d.Ignore = "("
	_, err := f.SaveDevice("eng", id, d)
	f.refused(err, "regular expression")
	d.Ignore = `//.*\d\d:\d\d`
	_, err = f.SaveDevice("eng", id, d)
	f.ok(err)
	f.state(id, Confirmed)
	_, err = f.AddBackup("tech", FromUpload, id, time.Now().AddDate(0, 0, -3), text("a"))
	f.refused(err, "later backup")
	_, err = f.AddBackup("tech", FromUpload, id, time.Now().Add(time.Hour), text("a"))
	f.refused(err, "future")
	f.ok(f.db.Update(func(tx *store.Tx) error {
		b, _ := f.lastBackup(tx, id)
		b.At = time.Now().AddDate(0, 0, -8)
		return f.backups.Update(tx, &b)
	}))
	f.state(id, Overdue)
}

func TestFolder(t *testing.T) {
	f := start(t)
	id := f.device(Device{Code: "PLC-7"})
	drop := func(name, body string, age time.Duration) string {
		p := filepath.Join(f.drop, filepath.FromSlash(name))
		f.ok(os.WriteFile(p, []byte(body), 0o600))
		when := time.Now().Add(-age)
		f.ok(os.Chtimes(p, when, when))
		return p
	}
	old := drop("PLC-7/a.st", "PROGRAM P\n x := 1;\nEND_PROGRAM", 2*time.Hour)
	drop("PLC-7/b.st", "PROGRAM P\n x := 2;\nEND_PROGRAM", time.Hour)
	fresh := drop("PLC-7/c.st", "half", 0)
	drop("lost.zip", "x", time.Hour)
	n, err := f.ScanFolder(time.Minute)
	f.ok(err)
	if _, problems := f.Folder(); n != 2 || len(problems) != 1 || problems[0].Path != "lost.zip" {
		t.Fatalf("%d taken, %+v", n, problems)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("a file that was taken is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh file was taken")
	}
	v, err := f.DeviceByID(id)
	f.ok(err)
	if len(v.Backups) != 2 || v.Backups[0].Files[0].Name != "b.st" || time.Since(v.Backups[0].At) < 50*time.Minute {
		t.Fatalf("%+v", v.Backups)
	}
}

func TestPruneAndDamage(t *testing.T) {
	f := start(t)
	id := f.device(Device{Code: "A"})
	f.first(id, "a := 1;")
	for _, end := range []string{" ", "  ", "   "} {
		f.backup(id, "a := 1;"+end)
	}
	n, err := f.Prune(time.Now().AddDate(0, 0, 181))
	f.ok(err)
	v := f.state(id, Confirmed)
	if n != 3 || !v.Backups[1].Pruned || v.Backups[0].Pruned {
		t.Fatalf("%d pruned", n)
	}
	if f.files.Check(v.Backups[1].Files[0].SHA) == nil {
		t.Fatal("the file is still there")
	}
	c, err := f.CheckFiles("eng")
	f.ok(err)
	if c.Checked != 2 || len(c.Bad) != 0 {
		t.Fatalf("%d checked, %v", c.Checked, c.Bad)
	}
	sha := v.Ref.Files[0].SHA
	f.ok(os.WriteFile(filepath.Join(f.dir, "files", sha[:2], sha), []byte("rust"), 0o600))
	if c, err = f.CheckFiles("eng"); err != nil || len(c.Bad) != 1 || !strings.Contains(c.Bad[0], "damaged") {
		t.Fatalf("%v %v", c.Bad, err)
	}
	_, _, err = f.OpenFile("tech", false, v.Ref.ID, 0)
	f.refused(err, "cannot be used")
	f.backup(id, "a := 1;") // the same content heals the store
	if c, err = f.CheckFiles("eng"); err != nil || len(c.Bad) != 0 {
		t.Fatalf("%v %v", c.Bad, err)
	}
}

func TestImport(t *testing.T) {
	f := start(t)
	f.device(Device{Code: "P1"})
	added, skipped, err := f.ImportDevices("eng", []byte("Code;Name;Interval days\np1;Old;\nP2;Saw;14\n"))
	f.ok(err)
	list, err := f.Devices("saw", "")
	f.ok(err)
	if added != 1 || skipped != 1 || len(list) != 1 || list[0].IntervalDays != 14 || list[0].Critical != 2 {
		t.Fatalf("%d %d %+v", added, skipped, list)
	}
	_, _, err = f.ImportDevices("eng", []byte("code,critical\nP3,1\nP4,9\n"))
	f.refused(err, "Line 3")
	_, _, err = f.ImportDevices("eng", []byte("name\nx\n"))
	f.refused(err, "no column named code")
	if added, _, err = f.ImportDevices("eng", []byte("P7\nP8\n")); err != nil || added != 2 {
		t.Fatalf("%d %v", added, err)
	}
	for _, bad := range []string{"../x", "CON", "", "a b", "lpt1.x"} {
		if validCode(code(bad)) {
			t.Fatalf("%q was accepted", bad)
		}
	}
}
