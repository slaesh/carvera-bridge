package protocol

import (
	"fmt"
	"strings"
)

// ParserState holds modal G-code state parsed from Smoothieware `$G` responses.
type ParserState struct {
	WCS          string `json:"wcs,omitempty"`
	DistanceMode string `json:"distanceMode,omitempty"`
	Units        string `json:"units,omitempty"`
	Plane        string `json:"plane,omitempty"`
	Raw          string `json:"raw"`
}

// ParseParserState parses lines such as `[G0 G54 G17 G21 G90 G94 M0 M5 M9 T0 F0. S0.]`
// or `[GC:G0 G54 G17 G21 G90 ...]`.
func ParseParserState(line string) (ParserState, error) {
	s := strings.TrimSpace(line)
	start := strings.IndexByte(s, '[')
	end := strings.LastIndexByte(s, ']')
	if start < 0 || end <= start {
		return ParserState{}, fmt.Errorf("malformed parser state: %q", line)
	}
	inner := strings.TrimSpace(s[start+1 : end])
	inner = strings.TrimPrefix(inner, "GC:")
	tokens := strings.Fields(inner)
	if len(tokens) == 0 {
		return ParserState{}, fmt.Errorf("empty parser state: %q", line)
	}

	ps := ParserState{Raw: inner}
	for _, tok := range tokens {
		switch tok {
		case "G54", "G55", "G56", "G57", "G58", "G59", "G59.1", "G59.2", "G59.3":
			ps.WCS = tok
		case "G90", "G91":
			ps.DistanceMode = tok
		case "G20", "G21":
			ps.Units = tok
		case "G17", "G18", "G19":
			ps.Plane = tok
		}
	}
	if ps.WCS == "" && ps.DistanceMode == "" && ps.Units == "" && ps.Plane == "" {
		return ParserState{}, fmt.Errorf("no modal tokens in %q", line)
	}
	return ps, nil
}
