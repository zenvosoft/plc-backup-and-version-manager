// Package program reads controller program files and splits them into blocks,
// so that two versions can be compared by what they do and not by their bytes.
//
// It knows Rockwell L5X, PLCopen XML, and text sources with IEC or Siemens
// blocks (SCL, AWL, ST), also inside ZIP archives. Everything else is compared
// as plain text, or by its fingerprint if it is not text.
package program

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Limits that keep a hostile or very large archive from using up the memory.
const (
	MaxParse   = 32 << 20 // larger files are compared by fingerprint
	maxEntries = 5000
	maxUnpack  = 128 << 20
)

// Block is one named part of a program, such as a routine or a function block.
type Block struct {
	File string
	Kind string
	Name string
	Text string // normalised, one statement or rung per line
}

// Key identifies the block in another version.
func (b Block) Key() string { return b.File + "\x00" + b.Kind + "\x00" + b.Name }

// Title is the name for people.
func (b Block) Title() string {
	if b.Name == "" {
		return b.Kind
	}
	return b.Kind + " " + b.Name
}

// File is a program file as it was received. Without Data, a very large file is
// compared by its size and SHA-256.
type File struct {
	Name string
	Data []byte
	Size int64
	SHA  string
}

// Rules say which differences do not matter.
type Rules struct {
	Values bool             // compare tag values, too
	Ignore []*regexp.Regexp // text that is left out before comparing
}

// ParseRules reads one regular expression per line.
func ParseRules(values bool, text string) (Rules, error) {
	r := Rules{Values: values}
	for i, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		x, err := regexp.Compile(line)
		if err != nil {
			return r, fmt.Errorf("line %d is not a regular expression: %w", i+1, err)
		}
		r.Ignore = append(r.Ignore, x)
	}
	return r, nil
}

func (r Rules) clean(text string) string {
	for _, x := range r.Ignore {
		text = x.ReplaceAllString(text, "")
	}
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
	out := lines[:0]
	for _, l := range lines {
		if l = strings.TrimRight(l, " \t"); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// Blocks splits files into blocks in a stable order.
func Blocks(files []File, rules Rules) []Block {
	var out []Block
	for _, f := range files {
		name := ""
		if len(files) > 1 {
			name = f.Name
		}
		if f.Data == nil && f.SHA != "" {
			out = append(out, binary(name, f.Name, f.Size, f.SHA))
			continue
		}
		out = append(out, one(name, f.Name, f.Data, rules, true)...)
	}
	// Names that occur twice would hide each other.
	seen := map[string]int{}
	for i := range out {
		out[i].Text = rules.clean(out[i].Text)
		k := out[i].Key()
		if seen[k]++; seen[k] > 1 {
			out[i].Name += fmt.Sprintf(" (%d)", seen[k])
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// Fingerprint is equal for programs without a difference that matters.
func Fingerprint(blocks []Block) string {
	h := sha256.New()
	for _, b := range blocks {
		fmt.Fprintf(h, "%q %q %q %q\n", b.File, b.Kind, b.Name, b.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func binary(prefix, name string, size int64, sha string) Block {
	return Block{prefix, "Binary file", name, fmt.Sprintf("%d bytes, SHA-256 %s", size, sha)}
}

func one(prefix, name string, data []byte, rules Rules, unpack bool) []Block {
	if unpack && bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		if out, err := fromZip(prefix, data, rules); err == nil {
			return out
		}
	}
	text, ok := Text(data)
	if !ok || len(data) > MaxParse {
		sum := sha256.Sum256(data)
		return []Block{binary(prefix, name, int64(len(data)), hex.EncodeToString(sum[:]))}
	}
	if strings.HasPrefix(strings.TrimSpace(text), "<") {
		if out, err := fromXML(prefix, text, rules); err == nil && len(out) > 0 {
			return out
		}
	}
	if out := fromSource(prefix, text); len(out) > 0 {
		return out
	}
	return []Block{{prefix, "Text file", name, text}}
}

// Text decodes UTF-8, UTF-16 with a byte order mark, and old single byte text.
func Text(data []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(data, []byte("\xff\xfe")), bytes.HasPrefix(data, []byte("\xfe\xff")):
		u := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			if data[0] == 0xff {
				u = append(u, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(u)), true
	case bytes.IndexByte(data, 0) >= 0:
		return "", false
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if utf8.Valid(data) {
		return string(data), true
	}
	odd := 0
	r := make([]rune, len(data))
	for i, b := range data {
		if b < 9 || (b > 13 && b < 32) || (b > 126 && b < 160) {
			odd++
		}
		r[i] = rune(b)
	}
	return string(r), odd*50 < len(data)
}

func fromZip(prefix string, data []byte, rules Rules) ([]Block, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(z.File) > maxEntries {
		return nil, errors.New("too many files in the archive")
	}
	if prefix != "" {
		prefix += "/"
	}
	var out []Block
	left := int64(maxUnpack)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := strings.ReplaceAll(f.Name, "\\", "/")
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(r, left+1))
		r.Close()
		if err != nil {
			return nil, err
		}
		if left -= int64(len(raw)); left < 0 {
			return nil, errors.New("the archive is too large to look inside")
		}
		out = append(out, one(prefix+name, name, raw, rules, false)...)
	}
	return out, nil
}

var (
	reHead = regexp.MustCompile(`(?i)^\s*(ORGANIZATION_BLOCK|FUNCTION_BLOCK|FUNCTION|DATA_BLOCK|PROGRAM|INTERFACE|TYPE)\b[ \t]*("[^"]+"|[A-Za-z_][\w.]*(?:[ \t]+\d+)?)?`)
	reEnd  = regexp.MustCompile(`(?i)^\s*END_(ORGANIZATION_BLOCK|FUNCTION_BLOCK|FUNCTION|DATA_BLOCK|PROGRAM|INTERFACE|TYPE)\b`)
	kinds  = map[string]string{
		"ORGANIZATION_BLOCK": "Organisation block", "FUNCTION_BLOCK": "Function block", "FUNCTION": "Function",
		"DATA_BLOCK": "Data block", "PROGRAM": "Program", "INTERFACE": "Interface", "TYPE": "Data type",
	}
)

// fromSource splits a text source at the heads of its blocks.
func fromSource(prefix, text string) []Block {
	var out []Block
	var rest, body []string
	var open *Block
	end := ""
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if open == nil {
			m := reHead.FindStringSubmatch(line)
			if m == nil {
				rest = append(rest, line)
				continue
			}
			end = strings.ToUpper(m[1])
			name := strings.Trim(m[2], `"`)
			open, body = &Block{File: prefix, Kind: kinds[end], Name: name}, nil
		}
		body = append(body, line)
		if m := reEnd.FindStringSubmatch(line); m != nil && strings.EqualFold(m[1], end) {
			// TYPE has its name on the next line in some dialects.
			if open.Name == "" && len(body) > 1 {
				open.Name = strings.TrimSpace(strings.Trim(strings.SplitN(body[1], ":", 2)[0], " \t\""))
			}
			open.Text = strings.Join(body, "\n")
			out = append(out, *open)
			open = nil
		}
	}
	if open != nil { // the end is missing; keep the text
		open.Text = strings.Join(body, "\n")
		out = append(out, *open)
	}
	if len(out) == 0 {
		return nil
	}
	if text := strings.TrimSpace(strings.Join(rest, "\n")); text != "" {
		out = append(out, Block{File: prefix, Kind: "Text between the blocks", Text: text})
	}
	return out
}

type node struct {
	name  string
	attr  map[string]string
	text  string
	nodes []*node
}

func (n *node) find(name string) *node {
	for _, c := range n.nodes {
		if strings.EqualFold(c.name, name) {
			return c
		}
	}
	return &node{}
}

func parse(text string) (*node, error) {
	d := xml.NewDecoder(strings.NewReader(text))
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil } // already decoded
	root := &node{}
	stack := []*node{root}
	for {
		t, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		top := stack[len(stack)-1]
		switch t := t.(type) {
		case xml.StartElement:
			n := &node{name: t.Name.Local, attr: map[string]string{}}
			for _, a := range t.Attr {
				if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
					n.attr[a.Name.Local] = a.Value
				}
			}
			top.nodes = append(top.nodes, n)
			if len(stack) > 200 {
				return nil, errors.New("nested too deeply")
			}
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.text += string(t)
		}
	}
	if len(root.nodes) != 1 {
		return nil, errors.New("no root element")
	}
	return root.nodes[0], nil
}

// Attributes that change with every export, or only describe the drawing.
var noise = map[string]bool{
	"exportdate": true, "exportoptions": true, "lastmodifieddate": true, "projectcreationdate": true, "createddate": true, "createdby": true,
	"editeddate": true, "editedby": true, "softwarerevision": true, "creationdatetime": true, "modificationdatetime": true,
	"localid": true, "height": true, "width": true, "x": true, "y": true, "globalid": true,
}

// Elements without an effect on the machine.
var skipped = map[string]bool{"position": true, "fileheader": true, "coordinateinfo": true, "relposition": true}

func (n *node) write(b *strings.Builder, depth int, rules Rules) {
	if skipped[strings.ToLower(n.name)] {
		return
	}
	pad := strings.Repeat("  ", depth)
	switch n.name {
	case "Rung":
		// Without the number: a new rung would change all rungs below it.
		if c := strings.TrimSpace(n.find("Comment").text); c != "" {
			b.WriteString(pad + "// " + strings.Join(strings.Fields(c), " ") + "\n")
		}
		b.WriteString(pad + "RUNG " + strings.TrimSpace(n.find("Text").text) + "\n")
		return
	case "Line":
		b.WriteString(pad + strings.TrimRight(strings.Trim(n.text, "\r\n"), " \t") + "\n")
		return
	case "Data", "DefaultData", "ForceData":
		if !rules.Values {
			return
		}
	}
	b.WriteString(pad + n.name)
	keys := make([]string, 0, len(n.attr))
	for k := range n.attr {
		if !noise[strings.ToLower(k)] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(b, " %s=%q", k, n.attr[k])
	}
	b.WriteString("\n")
	for _, l := range strings.Split(n.text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			b.WriteString(pad + "  " + l + "\n")
		}
	}
	for _, c := range n.nodes {
		c.write(b, depth+1, rules)
	}
}

func (n *node) body(rules Rules, without ...string) string {
	c := *n
	c.nodes = nil
	for _, x := range n.nodes {
		if !slices.Contains(without, x.name) {
			c.nodes = append(c.nodes, x)
		}
	}
	var b strings.Builder
	c.write(&b, 0, rules)
	return b.String()
}

func fromXML(prefix, text string, rules Rules) ([]Block, error) {
	root, err := parse(text)
	if err != nil {
		return nil, err
	}
	var out []Block
	add := func(kind, name string, n *node, without ...string) {
		out = append(out, Block{prefix, kind, name, n.body(rules, without...)})
	}
	switch strings.ToLower(root.name) {
	case "rslogix5000content":
		c := root.find("Controller")
		add("Controller", c.attr["Name"], c, "DataTypes", "Modules", "AddOnInstructionDefinitions", "Tags", "Programs", "Tasks")
		for _, x := range c.find("DataTypes").nodes {
			add("Data type", x.attr["Name"], x)
		}
		for _, x := range c.find("Modules").nodes {
			add("Module", x.attr["Name"], x)
		}
		for _, x := range c.find("AddOnInstructionDefinitions").nodes {
			add("Add-On Instruction", x.attr["Name"], x)
		}
		for _, x := range c.find("Tags").nodes {
			add("Tag", x.attr["Name"], x)
		}
		for _, p := range c.find("Programs").nodes {
			add("Program", p.attr["Name"], p, "Tags", "Routines")
			for _, x := range p.find("Tags").nodes {
				add("Tag", p.attr["Name"]+"."+x.attr["Name"], x)
			}
			for _, x := range p.find("Routines").nodes {
				add("Routine", p.attr["Name"]+"."+x.attr["Name"], x)
			}
		}
		for _, x := range c.find("Tasks").nodes {
			add("Task", x.attr["Name"], x)
		}
	case "project": // PLCopen TC6
		types := root.find("types")
		for _, x := range types.find("dataTypes").nodes {
			add("Data type", x.attr["name"], x)
		}
		for _, x := range types.find("pous").nodes {
			kind := map[string]string{"program": "Program", "functionblock": "Function block", "function": "Function"}[strings.ToLower(x.attr["pouType"])]
			if kind == "" {
				kind = "Program unit"
			}
			add(kind, x.attr["name"], x)
		}
		for _, x := range root.find("instances").find("configurations").nodes {
			add("Configuration", x.attr["name"], x)
		}
	default:
		add("XML document", root.name, root)
	}
	return out, nil
}
