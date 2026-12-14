package main

import (
	"fmt"
	"os"
	"strings"
)

// Colours for the panes: 24-bit when the terminal says it can, and the nearest
// of the 256 standard ones otherwise.

type rgb struct{ r, g, b int }

var trueColor = func() bool {
	c := strings.ToLower(os.Getenv("COLORTERM"))
	return c == "truecolor" || c == "24bit"
}()

// cube256 is the nearest colour of xterm's 6x6x6 cube or grey ramp.
func cube256(c rgb) int {
	level := func(v int) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return (v - 35) / 40
	}
	r, g, b := level(c.r), level(c.g), level(c.b)
	steps := []int{0, 95, 135, 175, 215, 255}
	dist := func(x, y, z int) int {
		return (c.r-x)*(c.r-x) + (c.g-y)*(c.g-y) + (c.b-z)*(c.b-z)
	}
	cube := 16 + 36*r + 6*g + b
	best := dist(steps[r], steps[g], steps[b])
	avg := (c.r + c.g + c.b) / 3
	k := min(23, max(0, (avg-8)/10))
	gv := 8 + 10*k
	if dist(gv, gv, gv) < best {
		return 232 + k
	}
	return cube
}

func fg(c rgb) string {
	if trueColor {
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.r, c.g, c.b)
	}
	return fmt.Sprintf("\x1b[38;5;%dm", cube256(c))
}

func bg(c rgb) string {
	if trueColor {
		return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", c.r, c.g, c.b)
	}
	return fmt.Sprintf("\x1b[48;5;%dm", cube256(c))
}

// stripSGR drops colour codes, to measure how wide a coloured line is.
func stripSGR(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] == ';' || (s[j] >= '0' && s[j] <= '9')) {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
