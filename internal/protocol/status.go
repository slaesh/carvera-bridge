package protocol

import (
	"fmt"
	"strconv"
	"strings"
)

type Vec4 struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
	A float64 `json:"a"`
}

type FeedStatus struct {
	Current     float64 `json:"current"`
	Target      float64 `json:"target"`
	OverridePct int     `json:"overridePct"`
}

type SpindleStatus struct {
	CurrentRpm  float64  `json:"currentRpm"`
	TargetRpm   float64  `json:"targetRpm"`
	OverridePct float64  `json:"overridePct"`
	VacuumMode  *int     `json:"vacuumMode,omitempty"`
	TempC       *float64 `json:"tempC,omitempty"`
	ExtOutMode  *int     `json:"extOutMode,omitempty"`
}

type ToolStatus struct {
	Current          int      `json:"current"`
	TLO              float64  `json:"tlo"`
	Target           int      `json:"target"`
	TargetColletSize *float64 `json:"targetColletSize,omitempty"`
}

type LaserStatus struct {
	Mode    int     `json:"mode"`
	State   int     `json:"state"`
	Testing int     `json:"testing"`
	Power   float64 `json:"power"`
	Scale   float64 `json:"scale"`
}

type JobStatus struct {
	Playing    bool `json:"playing"`
	Line       int  `json:"line"`
	Percent    int  `json:"percent"`
	ElapsedSec int  `json:"elapsedSec"`
}

type CutterCompStatus struct {
	Mode            int     `json:"mode"`
	Radius          float64 `json:"radius"`
	NominalDiameter float64 `json:"nominalDiameter"`
	Wear            float64 `json:"wear"`
}

// MachineStatus matches the parsed Carvera / Smoothieware status report.
type MachineStatus struct {
	State             string            `json:"state"`
	MPos              Vec4              `json:"mpos"`
	WPos              Vec4              `json:"wpos"`
	RotationAngle     float64           `json:"rotationAngle"`
	ActiveCoordSystem int               `json:"activeCoordSystem"`
	Feed              *FeedStatus       `json:"feed,omitempty"`
	Spindle           *SpindleStatus    `json:"spindle,omitempty"`
	Tool              *ToolStatus       `json:"tool,omitempty"`
	ProbeVoltage      *float64          `json:"probeVoltage,omitempty"`
	Laser             *LaserStatus      `json:"laser,omitempty"`
	Job               *JobStatus        `json:"job,omitempty"`
	ATCState          *int              `json:"atcState,omitempty"`
	MaxDelta          *float64          `json:"maxDelta,omitempty"`
	HaltReason        *int              `json:"haltReason,omitempty"`
	CutterComp        *CutterCompStatus `json:"cutterComp,omitempty"`
	ParserState       *ParserState      `json:"parserState,omitempty"`
	Diagnose          *DiagnoseState    `json:"diagnose,omitempty"`
}

// ParseStatusLine parses `<Idle|MPos:...|WPos:...|F:...|S:...|T:...|L:...|P:...|CC:...>`
// matching Carvera_Controller/Controller.py:parseBracketAngle.
func ParseStatusLine(line string) (MachineStatus, error) {
	start := strings.IndexByte(line, '<')
	end := strings.LastIndexByte(line, '>')
	if start < 0 || end <= start {
		return MachineStatus{}, fmt.Errorf("malformed status report: %q", line)
	}
	parts := strings.Split(line[start+1:end], "|")
	if len(parts) == 0 || parts[0] == "" {
		return MachineStatus{}, fmt.Errorf("empty status state: %q", line)
	}

	st := MachineStatus{
		State: parts[0],
		Tool:  &ToolStatus{Current: -1, Target: -1},
	}

	fields := make(map[string][]float64, len(parts))
	for _, p := range parts[1:] {
		idx := strings.IndexByte(p, ':')
		if idx <= 0 {
			continue
		}
		key := p[:idx]
		rawVals := strings.Split(p[idx+1:], ",")
		vals := make([]float64, 0, len(rawVals))
		for _, rv := range rawVals {
			if f, err := strconv.ParseFloat(strings.TrimSpace(rv), 64); err == nil {
				vals = append(vals, f)
			}
		}
		fields[key] = vals
	}

	if v, ok := fields["MPos"]; ok && len(v) >= 3 {
		st.MPos = Vec4{X: v[0], Y: v[1], Z: v[2]}
		if len(v) > 3 {
			st.MPos.A = v[3]
		}
	}
	if v, ok := fields["WPos"]; ok && len(v) >= 3 {
		st.WPos = Vec4{X: v[0], Y: v[1], Z: v[2]}
		if len(v) > 3 {
			st.WPos.A = v[3]
		}
	}
	if v, ok := fields["R"]; ok && len(v) >= 1 {
		st.RotationAngle = v[0]
	}
	if v, ok := fields["G"]; ok && len(v) >= 1 {
		st.ActiveCoordSystem = int(v[0])
	}
	var legacySpindleTemp *float64
	if v, ok := fields["F"]; ok && len(v) >= 3 {
		st.Feed = &FeedStatus{
			Current:     v[0],
			Target:      v[1],
			OverridePct: int(v[2]),
		}
		if len(v) > 3 {
			t := v[3]
			legacySpindleTemp = &t
		}
	}
	if v, ok := fields["S"]; ok && len(v) >= 3 {
		sp := &SpindleStatus{
			CurrentRpm:  v[0],
			TargetRpm:   v[1],
			OverridePct: v[2],
			TempC:       legacySpindleTemp,
		}
		if len(v) > 3 {
			vm := int(v[3])
			sp.VacuumMode = &vm
		}
		if len(v) >= 9 || len(v) == 5 {
			t := v[4]
			sp.TempC = &t
		}
		if len(v) >= 10 {
			em := int(v[8])
			sp.ExtOutMode = &em
		} else if len(v) >= 8 {
			em := int(v[len(v)-1])
			sp.ExtOutMode = &em
		}
		st.Spindle = sp
	}
	if v, ok := fields["T"]; ok && len(v) >= 2 {
		t := &ToolStatus{
			Current: int(v[0]),
			TLO:     v[1],
			Target:  -1,
		}
		if len(v) > 2 {
			t.Target = int(v[2])
		}
		if len(v) > 3 {
			cs := v[3]
			t.TargetColletSize = &cs
		}
		st.Tool = t
	}
	if v, ok := fields["W"]; ok && len(v) >= 1 {
		w := v[0]
		st.ProbeVoltage = &w
	}
	if v, ok := fields["L"]; ok && len(v) >= 5 {
		st.Laser = &LaserStatus{
			Mode:    int(v[0]),
			State:   int(v[1]),
			Testing: int(v[2]),
			Power:   v[3],
			Scale:   v[4],
		}
	}
	if v, ok := fields["P"]; ok && len(v) >= 3 {
		playing := true
		if len(v) >= 4 {
			playing = int(v[3]) != 0
		}
		st.Job = &JobStatus{
			Playing:    playing,
			Line:       int(v[0]),
			Percent:    int(v[1]),
			ElapsedSec: int(v[2]),
		}
	}
	if v, ok := fields["A"]; ok && len(v) >= 1 {
		a := int(v[0])
		st.ATCState = &a
	}
	if v, ok := fields["O"]; ok && len(v) >= 1 {
		o := v[0]
		st.MaxDelta = &o
	}
	if v, ok := fields["H"]; ok && len(v) >= 1 {
		h := int(v[0])
		st.HaltReason = &h
	}
	if v, ok := fields["CC"]; ok && len(v) >= 1 {
		cc := &CutterCompStatus{Mode: int(v[0])}
		if len(v) > 1 {
			cc.Radius = v[1]
		}
		if len(v) > 2 {
			cc.NominalDiameter = v[2]
		}
		if len(v) > 3 {
			cc.Wear = v[3]
		}
		st.CutterComp = cc
	}
	return st, nil
}
