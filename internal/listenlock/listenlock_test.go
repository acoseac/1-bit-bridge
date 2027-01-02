package listenlock

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestNothingSetChangesNothing: a bridge that is told nothing executes once,
// with the arguments and the environment it was given, and may bind what it
// likes. So does one that finds the mark alone, which means nothing and is
// only taken out.
func TestNothingSetChangesNothing(t *testing.T) {
	for name, given := range map[string][]string{
		"nothing set":    nil,
		"the mark alone": {lockedVar + "=1"},
		"another mark":   {lockedVar + "=2"},
		"an empty mark":  {lockedVar + "="},
	} {
		t.Run(name, func(t *testing.T) {
			args := []string{testBinary(t), "serve", "", "--config", "a file.yaml"}
			e := start(t, launch{args: args, env: given, orders: orders{Ports: []int{0}}})
			r := e.ran(t, 1)
			if !slices.Equal(r.Args, args) {
				t.Errorf("the arguments are %q, want %q", r.Args, args)
			}
			// Sorted, since a system may keep its environment in an order of
			// its own. Linux's own test has the order too.
			got, want := slices.Sorted(slices.Values(r.Env)), slices.Sorted(slices.Values(without(e.env)))
			if !slices.Equal(got, want) {
				t.Errorf("the environment is %q, want %q", got, want)
			}
			for what, got := range r.Saw {
				if got != bound {
					t.Errorf("%s: %s, want it %s", what, got, bound)
				}
			}
			if len(r.Saw) == 0 {
				t.Error("the program bound nothing")
			}
		})
	}
}

// TestAValueThatCannotBeReadIsNoStart: whatever isn't one to sixteen ports, or
// none, ends the start before anything else of it, on every system. The line
// doesn't repeat the value, which may hold anything.
func TestAValueThatCannotBeReadIsNoStart(t *testing.T) {
	seventeen := "20001"
	for port := 20002; port <= 20017; port++ {
		seventeen += fmt.Sprintf(",%d", port)
	}
	digits := strings.Repeat("9", 400)
	for name, value := range map[string]string{
		"empty":                    "",
		"a space":                  " ",
		"a space before":           " 20007",
		"a space between":          "20007, 21007",
		"a line end":               "20007\n",
		"port 0":                   "0",
		"past the last port":       "65536",
		"a leading zero":           "007",
		"a sign":                   "+5",
		"below zero":               "-5",
		"a port twice":             "5,5",
		"a comma at the end":       "5,",
		"a comma at the start":     ",5",
		"seventeen ports":          seventeen,
		"none in capitals":         "NONE",
		"none beside a port":       "none,5",
		"a range":                  "20007-20009",
		"a name":                   "https",
		"another base":             "0x50",
		"digits of another script": "٥",
		"400 digits":               digits,
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t, launch{env: []string{portsVar + "=" + value}})
			e.refused(t, 1, "its value can't be read", "20007,21007", noPort)
			if strings.Contains(e.stderr, "99999") {
				t.Errorf("the line repeats the value: %s", e.stderr)
			}
			// The mark beside it makes it no better.
			start(t, launch{env: []string{portsVar + "=" + value, lockedVar + "=1"}}).refused(t, 1, "its value can't be read")
		})
	}
}

// TestEachPortIsReadAsWritten is the other half: what the value may be.
func TestEachPortIsReadAsWritten(t *testing.T) {
	var sixteen []uint16
	var words []string
	for port := uint16(20001); port <= 20016; port++ {
		sixteen, words = append(sixteen, port), append(words, fmt.Sprint(port))
	}
	for value, want := range map[string][]uint16{
		"none":                   nil,
		"1":                      {1},
		"65535":                  {65535},
		"20007,21007":            {20007, 21007},
		"21007,20007,80":         {21007, 20007, 80},
		strings.Join(words, ","): sixteen,
	} {
		if got, ok := parse(value); !ok || !slices.Equal(got, want) {
			t.Errorf("parse(%q) = %v, %t, want %v", value, got, ok, want)
		}
	}
}

// TestAMarkOfAnotherValueIsNoStart: beside the ports, the mark is the first
// round's 1 or it is a mistake somebody has to look at.
func TestAMarkOfAnotherValueIsNoStart(t *testing.T) {
	for _, mark := range []string{"", "0", "2", "01", "1 ", "true"} {
		t.Run(fmt.Sprintf("%q", mark), func(t *testing.T) {
			for _, ports := range []string{"20007,21007", "none"} {
				start(t, launch{env: []string{portsVar + "=" + ports, lockedVar + "=" + mark}}).
					refused(t, 1, lockedVar+" beside it isn't 1")
			}
		})
	}
}
