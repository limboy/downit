package cli

import (
	"fmt"
	"strings"
)

// flags is a small parser that, unlike the standard one, accepts flags
// before and after arguments: `downit get <url> -a` and `downit get -a <url>`.
type flags struct {
	defs  []*flagDef
	names map[string]*flagDef
	args  []string
}

type flagDef struct {
	short, long string
	metavar     string
	help        string
	isBool      bool
	s           *string
	ss          *[]string
	b           *bool
	set         bool
}

func newFlags() *flags { return &flags{names: map[string]*flagDef{}} }

func (f *flags) add(d *flagDef) {
	f.defs = append(f.defs, d)
	if d.short != "" {
		f.names["-"+d.short] = d
	}
	for _, l := range strings.Split(d.long, ",") {
		if l = strings.TrimSpace(l); l != "" {
			f.names["--"+l] = d
		}
	}
}

func (f *flags) str(short, long, metavar, help string) *string {
	s := new(string)
	f.add(&flagDef{short: short, long: long, metavar: metavar, help: help, s: s})
	return s
}

func (f *flags) strSlice(short, long, metavar, help string) *[]string {
	ss := new([]string)
	f.add(&flagDef{short: short, long: long, metavar: metavar, help: help, ss: ss})
	return ss
}

func (f *flags) boolean(short, long, help string) *bool {
	b := new(bool)
	f.add(&flagDef{short: short, long: long, help: help, isBool: true, b: b})
	return b
}

func (f *flags) parse(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.args = append(f.args, args[i+1:]...)
			return nil
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			f.args = append(f.args, a)
			continue
		}
		name, val, hasVal := strings.Cut(a, "=")
		// Bundled short flags: -aq 720 is -a -q 720.
		if !strings.HasPrefix(a, "--") && len(name) > 2 && !hasVal {
			for j, c := range name[1:] {
				d := f.names["-"+string(c)]
				if d == nil {
					return fmt.Errorf("unknown flag -%c", c)
				}
				if d.isBool {
					*d.b, d.set = true, true
					continue
				}
				rest := name[2+j:]
				if rest == "" {
					if i+1 >= len(args) {
						return fmt.Errorf("-%c needs a value", c)
					}
					i++
					rest = args[i]
				}
				if d.ss != nil {
					*d.ss = append(*d.ss, rest)
				} else {
					*d.s = rest
				}
				d.set = true
				break
			}
			continue
		}
		d := f.names[name]
		if d == nil {
			return fmt.Errorf("unknown flag %s", name)
		}
		d.set = true
		if d.isBool {
			if hasVal {
				switch strings.ToLower(val) {
				case "true", "1", "yes", "on":
					*d.b = true
				case "false", "0", "no", "off":
					*d.b = false
				default:
					return fmt.Errorf("%s takes no value", name)
				}
			} else {
				*d.b = true
			}
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return fmt.Errorf("%s needs a value", name)
			}
			i++
			val = args[i]
		}
		if d.ss != nil {
			*d.ss = append(*d.ss, val)
		} else {
			*d.s = val
		}
	}
	return nil
}

func (f *flags) usage() string {
	var b strings.Builder
	rows := [][2]string{}
	w := 0
	for _, d := range f.defs {
		var names []string
		if d.short != "" {
			names = append(names, "-"+d.short)
		}
		for _, l := range strings.Split(d.long, ",") {
			if l = strings.TrimSpace(l); l != "" {
				names = append(names, "--"+l)
			}
		}
		left := strings.Join(names, ", ")
		if d.metavar != "" {
			left += " " + d.metavar
		}
		if d.short == "" {
			left = "    " + left
		}
		if len(left) > w {
			w = len(left)
		}
		rows = append(rows, [2]string{left, d.help})
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "  %-*s  %s\n", w, r[0], r[1])
	}
	return b.String()
}
