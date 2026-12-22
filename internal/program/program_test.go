package program

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf16"
)

const l5x = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<RSLogix5000Content SchemaRevision="1.0" SoftwareRevision="33.00" TargetName="Press" ExportDate="%s">
<Controller Use="Target" Name="Press" ProcessorType="1756-L83E" MajorRev="33" MinorRev="11" LastModifiedDate="%[1]s">
<Tags><Tag Name="Speed" TagType="Base" DataType="REAL"><Description><![CDATA[Line speed]]></Description><Data Format="L5K"><![CDATA[%s]]></Data></Tag></Tags>
<Programs><Program Name="Main" MainRoutineName="R01"><Tags/><Routines>
<Routine Name="R01" Type="RLL"><RLLContent>%s</RLLContent></Routine>
<Routine Name="Calc" Type="ST"><STContent><Line Number="0"><![CDATA[Speed := 1.5;]]></Line></STContent></Routine>
</Routines></Program></Programs></Controller></RSLogix5000Content>`

func rungs(texts ...string) string {
	var b strings.Builder
	for i, t := range texts {
		fmt.Fprintf(&b, `<Rung Number="%d" Type="N"><Comment><![CDATA[Step %s]]></Comment><Text><![CDATA[%s]]></Text></Rung>`, i, t, t)
	}
	return b.String()
}

func files(text string) []File { return []File{{Name: "press.L5X", Data: []byte(text)}} }

func TestL5X(t *testing.T) {
	a := Blocks(files(fmt.Sprintf(l5x, "Mon Dec 01", "12.5", rungs("XIC(A)OTE(B);", "XIC(C)OTE(D);"))), Rules{})
	same := Blocks(files(fmt.Sprintf(l5x, "Tue Dec 02", "99.9", rungs("XIC(A)OTE(B);", "XIC(C)OTE(D);"))), Rules{})
	if len(a) != 5 || Fingerprint(a) != Fingerprint(same) {
		t.Fatalf("%d blocks, changes %+v", len(a), Compare(a, same))
	}
	values := Rules{Values: true}
	if c := Compare(Blocks(files(fmt.Sprintf(l5x, "", "1", "")), values), Blocks(files(fmt.Sprintf(l5x, "", "2", "")), values)); len(c) != 1 || c[0].Block.Title() != "Tag Speed" {
		t.Fatalf("%+v", c)
	}
	now := Blocks(files(fmt.Sprintf(l5x, "x", "1", rungs("XIC(New)OTE(E);", "XIC(A)OTE(B);", "XIC(C)OTE(D);"))), Rules{})
	c := Compare(a, now)
	if len(c) != 1 || c[0].Block.Title() != "Routine Main.R01" || c[0].Plus != 2 || c[0].Minus != 0 {
		t.Fatalf("an inserted rung must be one change: %+v", c)
	}
}

func TestSources(t *testing.T) {
	scl := "FUNCTION_BLOCK \"Valve\"\r\nBEGIN\r\n  #Open := TRUE; // 12:00\r\nEND_FUNCTION_BLOCK\r\n\r\nDATA_BLOCK DB 10\r\n STRUCT x : INT; END_STRUCT;\r\nEND_DATA_BLOCK\r\nTYPE\n  Recipe : STRUCT a : INT; END_STRUCT\nEND_TYPE\n"
	b := Blocks([]File{{Name: "v.scl", Data: []byte(scl)}}, Rules{})
	var titles []string
	for _, x := range b {
		titles = append(titles, x.Title())
	}
	if got := strings.Join(titles, ", "); got != "Data block DB 10, Data type Recipe, Function block Valve" {
		t.Fatal(got)
	}
	rules, err := ParseRules(false, `//.*\d\d:\d\d`)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(scl, "12:00", "13:30", 1)
	if Fingerprint(Blocks([]File{{Name: "v.scl", Data: []byte(scl)}}, rules)) != Fingerprint(Blocks([]File{{Name: "v.scl", Data: []byte(other)}}, rules)) {
		t.Fatal("the ignored text still counts")
	}
	u := utf16.Encode([]rune(scl))
	raw := []byte{0xff, 0xfe}
	for _, x := range u {
		raw = append(raw, byte(x), byte(x>>8))
	}
	if Fingerprint(Blocks([]File{{Name: "v.awl", Data: raw}}, Rules{})) != Fingerprint(b) {
		t.Fatal("UTF-16 is read differently")
	}
	if _, err := ParseRules(false, "ok\n("); err == nil {
		t.Fatal("a broken expression was accepted")
	}
}

func TestPLCopenAndBinary(t *testing.T) {
	const x = `<project xmlns="http://www.plcopen.org/xml/tc6_0201"><fileHeader creationDateTime="%s"/><types><dataTypes/><pous><pou name="Mixer" pouType="functionBlock"><body><ST><xhtml xmlns="http://www.w3.org/1999/xhtml">%s</xhtml></ST></body></pou></pous></types></project>`
	a, b := Blocks(files(fmt.Sprintf(x, "1", "a := 1;\nb := 2;")), Rules{}), Blocks(files(fmt.Sprintf(x, "2", "a := 1;\nb := 3;")), Rules{})
	c := Compare(a, b)
	if len(c) != 1 || c[0].Block.Title() != "Function block Mixer" || c[0].Plus != 1 || c[0].Minus != 1 {
		t.Fatalf("%+v", c)
	}
	d := Blocks([]File{{Name: "p.ACD", Data: []byte{0, 1, 2}}}, Rules{})
	if len(d) != 1 || d[0].Kind != "Binary file" {
		t.Fatalf("%+v", d)
	}
}

func TestZip(t *testing.T) {
	pack := func(n int) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, name := range []string{"src/a.st", "src/b.st", "hw.bin"} {
			w, _ := z.Create(name)
			if name == "hw.bin" {
				_, _ = w.Write([]byte{0, 1})
			} else {
				fmt.Fprintf(w, "PROGRAM P\n x := %d;\nEND_PROGRAM", n)
			}
		}
		_ = z.Close()
		return b.Bytes()
	}
	a, b := Blocks([]File{{Name: "x.zip", Data: pack(1)}}, Rules{}), Blocks([]File{{Name: "x.zip", Data: pack(2)}}, Rules{})
	if len(a) != 3 || len(Compare(a, b)) != 2 {
		t.Fatalf("%d blocks, %d changes", len(a), len(Compare(a, b)))
	}
	if c := Compare(a, a[:2]); len(c) != 1 || c[0].State != Removed {
		t.Fatalf("%+v", c)
	}
}

// Applying the steps to the old text must give the new text.
func TestDiffRandom(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for range 2000 {
		a, b := make([]string, rnd.Intn(12)), make([]string, rnd.Intn(12))
		for i := range a {
			a[i] = string(rune('a' + rnd.Intn(4)))
		}
		for i := range b {
			b[i] = string(rune('a' + rnd.Intn(4)))
		}
		steps, ok := edits(a, b)
		if !ok {
			t.Fatal("gave up")
		}
		i, j := 0, 0
		for _, s := range steps {
			if s == ' ' && a[i] != b[j] {
				t.Fatalf("%v %v %q", a, b, steps)
			}
			if s != '+' {
				i++
			}
			if s != '-' {
				j++
			}
		}
		if i != len(a) || j != len(b) {
			t.Fatalf("%v %v %q", a, b, steps)
		}
	}
}
