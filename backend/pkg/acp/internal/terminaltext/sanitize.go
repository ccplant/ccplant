// Package terminaltext normalizes terminal output for display as plain text.
package terminaltext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxOutputBytes = 64 * 1024

func CleanLabel(value string) string {
	var escape Sanitizer
	clean, _ := escape.Clean(value, 4096)
	return clean
}

type Sanitizer uint8

const (
	terminalText Sanitizer = iota
	terminalEscape
	terminalIntermediate
	terminalCSI
	terminalString
	terminalStringEscape
)

// Escape state survives chunk boundaries, including OSC hyperlinks and
// sequences split immediately after ESC.
func (state *Sanitizer) Clean(input string, budget int) (string, bool) {
	var result strings.Builder
	for _, r := range input {
		switch *state {
		case terminalText:
			switch r {
			case 0x1b:
				*state = terminalEscape
			case 0x9b:
				*state = terminalCSI
			case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
				*state = terminalString
			default:
				if !unicode.IsControl(r) || r == '\n' || r == '\t' {
					if result.Len()+utf8.RuneLen(r) > budget {
						return result.String(), true
					}
					result.WriteRune(r)
				}
			}
		case terminalEscape:
			switch {
			case r == '[':
				*state = terminalCSI
			case r == ']' || r == 'P' || r == 'X' || r == '^' || r == '_':
				*state = terminalString
			case r >= 0x20 && r <= 0x2f:
				*state = terminalIntermediate
			default:
				*state = terminalText
			}
		case terminalCSI:
			if r >= 0x40 && r <= 0x7e {
				*state = terminalText
			}
		case terminalIntermediate:
			if r >= 0x30 {
				*state = terminalText
			}
		case terminalString:
			switch r {
			case 0x07, 0x9c:
				*state = terminalText
			case 0x1b:
				*state = terminalStringEscape
			}
		case terminalStringEscape:
			if r == '\\' {
				*state = terminalText
			} else {
				*state = terminalString
			}
		}
	}
	return result.String(), false
}
