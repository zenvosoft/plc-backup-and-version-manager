package program

import "strings"

// Change states of a block.
const (
	Added   = "added"
	Removed = "removed"
	Changed = "changed"
)

// Change is a block that differs between two versions.
type Change struct {
	State string
	Block Block // the new block, or the old one if it was removed
	Lines []Line
	Plus  int
	Minus int
	Large bool // too different to compare line by line
}

// Line is one line of a comparison: ' ' same, '-' old, '+' new, '~' lines left out.
type Line struct {
	Sign byte
	Old  int
	New  int
	Text string
	N    int // lines left out
}

// Mark is the sign for the page.
func (l Line) Mark() string { return string(l.Sign) }

// Class is the style of the line.
func (l Line) Class() string {
	switch l.Sign {
	case '-':
		return "del"
	case '+':
		return "add"
	case '~':
		return "skip"
	}
	return ""
}

// Compare lists the blocks that differ. Both lists must come from Blocks.
func Compare(old, now []Block) []Change {
	before := make(map[string]Block, len(old))
	for _, b := range old {
		before[b.Key()] = b
	}
	var out []Change
	for _, b := range now {
		o, ok := before[b.Key()]
		delete(before, b.Key())
		switch {
		case !ok:
			out = append(out, Change{State: Added, Block: b, Plus: count(b.Text)})
		case o.Text != b.Text:
			c := Change{State: Changed, Block: b}
			c.Lines, c.Plus, c.Minus, c.Large = diff(split(o.Text), split(b.Text))
			out = append(out, c)
		}
	}
	for _, b := range old {
		if _, gone := before[b.Key()]; gone {
			out = append(out, Change{State: Removed, Block: b, Minus: count(b.Text)})
		}
	}
	return out
}

func split(s string) []string { return strings.Split(s, "\n") }

func count(s string) int {
	if s == "" {
		return 0
	}
	return len(split(s))
}

const (
	maxEdits = 1500
	around   = 3
)

// diff finds the shortest list of changed lines (E. W. Myers, 1986).
func diff(a, b []string) (lines []Line, plus, minus int, large bool) {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	x, y := a[head:len(a)-tail], b[head:len(b)-tail]
	steps, ok := edits(x, y)
	if !ok {
		return nil, len(y), len(x), true
	}
	i, j := 0, 0
	put := func(sign byte) {
		l := Line{Sign: sign}
		if sign != '+' {
			l.Old, l.Text = i+1, a[i]
			i++
		}
		if sign != '-' {
			l.New, l.Text = j+1, b[j]
			j++
		}
		switch sign {
		case '+':
			plus++
		case '-':
			minus++
		}
		lines = append(lines, l)
	}
	for range head {
		put(' ')
	}
	for _, s := range steps {
		put(s)
	}
	for range tail {
		put(' ')
	}
	return shorten(lines), plus, minus, false
}

func edits(a, b []string) ([]byte, bool) {
	limit := min(len(a)+len(b), maxEdits)
	mid := limit + 1
	v := make([]int, 2*limit+3)
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, append([]int(nil), v[mid-d-1:mid+d+2]...))
		for k := -d; k <= d; k += 2 {
			i := 0
			if k == -d || (k != d && v[mid+k-1] < v[mid+k+1]) {
				i = v[mid+k+1]
			} else {
				i = v[mid+k-1] + 1
			}
			for i < len(a) && i-k < len(b) && a[i] == b[i-k] {
				i++
			}
			v[mid+k] = i
			if i >= len(a) && i-k >= len(b) {
				return back(trace, len(a), len(b)), true
			}
		}
	}
	return nil, false
}

// back walks from the end to the start and returns the steps in order.
func back(trace [][]int, i, j int) []byte {
	var out []byte
	for d := len(trace) - 1; d > 0; d-- {
		v, mid, k := trace[d], d+1, i-j
		from := k - 1
		if k == -d || (k != d && v[mid+k-1] < v[mid+k+1]) {
			from = k + 1
		}
		pi := v[mid+from]
		pj := pi - from
		for i > pi && j > pj {
			out = append(out, ' ')
			i, j = i-1, j-1
		}
		if from == k+1 {
			out = append(out, '+')
			j--
		} else {
			out = append(out, '-')
			i--
		}
	}
	for ; i > 0; i-- { // the same lines at the start
		out = append(out, ' ')
	}
	for a, b := 0, len(out)-1; a < b; a, b = a+1, b-1 {
		out[a], out[b] = out[b], out[a]
	}
	return out
}

func shorten(in []Line) []Line {
	keep := make([]bool, len(in))
	for i, l := range in {
		if l.Sign == ' ' {
			continue
		}
		for j := max(0, i-around); j <= min(len(in)-1, i+around); j++ {
			keep[j] = true
		}
	}
	var out []Line
	for i, l := range in {
		if keep[i] {
			out = append(out, l)
		} else if n := len(out); n > 0 && out[n-1].Sign == '~' {
			out[n-1].N++
		} else {
			out = append(out, Line{Sign: '~', N: 1})
		}
	}
	return out
}
