package protocol

import (
	"fmt"
	"strconv"
	"strings"
)

// DiagnoseState matches Carvera's `{S:...|L:...|F:...|V:...|G:...|T:...|R:...|E:...|P:...|A:...|I:...|RSSI:...}`
// report returned by the `diagnose` shell command (verified against Carvera_Controller/Controller.py:parseBigParentheses).
type DiagnoseState struct {
	SpindleOn           *bool `json:"spindleOn,omitempty"`
	SpindleLevel        *int  `json:"spindleLevel,omitempty"`
	LaserOn             *bool `json:"laserOn,omitempty"`
	LaserLevel          *int  `json:"laserLevel,omitempty"`
	SpindleFanOn        *bool `json:"spindleFanOn,omitempty"`
	SpindleFanLevel     *int  `json:"spindleFanLevel,omitempty"`
	VacuumOn            *bool `json:"vacuumOn,omitempty"`
	VacuumLevel         *int  `json:"vacuumLevel,omitempty"`
	LightOn             *bool `json:"lightOn,omitempty"`
	ToolSensorPowerOn   *bool `json:"toolSensorPowerOn,omitempty"`
	AirOn               *bool `json:"airOn,omitempty"`
	WirelessProbeCharge *bool `json:"wirelessProbeCharge,omitempty"`
	EndstopXMin         *bool `json:"endstopXMin,omitempty"`
	EndstopXMax         *bool `json:"endstopXMax,omitempty"`
	EndstopYMin         *bool `json:"endstopYMin,omitempty"`
	EndstopYMax         *bool `json:"endstopYMax,omitempty"`
	EndstopZMax         *bool `json:"endstopZMax,omitempty"`
	CoverOpen           *bool `json:"coverOpen,omitempty"`
	ProbeTriggered      *bool `json:"probeTriggered,omitempty"`
	CalibrateTriggered  *bool `json:"calibrateTriggered,omitempty"`
	AtcHome             *bool `json:"atcHome,omitempty"`
	ToolSensorTriggered *bool `json:"toolSensorTriggered,omitempty"`
	EStopTriggered      *bool `json:"eStopTriggered,omitempty"`
	RSSI                *int  `json:"rssi,omitempty"`
}

func boolPtr(v int) *bool {
	b := v != 0
	return &b
}

func intPtr(v int) *int {
	c := v
	return &c
}

// ParseDiagnoseReport parses `{S:0,5000|L:0,0|F:1,0|V:0,1|G:0|T:0|R:0|E:0,0,0,0,0,0|P:0,0|A:1,0|RSSI:-57}`.
func ParseDiagnoseReport(line string) (DiagnoseState, error) {
	start := strings.IndexByte(line, '{')
	end := strings.LastIndexByte(line, '}')
	if start < 0 || end <= start {
		return DiagnoseState{}, fmt.Errorf("malformed diagnose report: %q", line)
	}
	body := line[start+1 : end]
	parts := strings.Split(body, "|")
	var ds DiagnoseState
	matched := 0

	for _, part := range parts {
		idx := strings.IndexByte(part, ':')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(part[:idx])
		rawVals := strings.Split(strings.TrimSpace(part[idx+1:]), ",")
		vals := make([]int, 0, len(rawVals))
		ok := true
		for _, rv := range rawVals {
			n, err := strconv.Atoi(strings.TrimSpace(rv))
			if err != nil {
				ok = false
				break
			}
			vals = append(vals, n)
		}
		if !ok || len(vals) == 0 {
			continue
		}
		matched++
		switch key {
		case "S":
			ds.SpindleOn = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.SpindleLevel = intPtr(vals[1])
			}
		case "L":
			ds.LaserOn = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.LaserLevel = intPtr(vals[1])
			}
		case "F":
			ds.SpindleFanOn = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.SpindleFanLevel = intPtr(vals[1])
			}
		case "V":
			ds.VacuumOn = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.VacuumLevel = intPtr(vals[1])
			}
		case "G":
			ds.LightOn = boolPtr(vals[0])
		case "T":
			ds.ToolSensorPowerOn = boolPtr(vals[0])
		case "R":
			ds.AirOn = boolPtr(vals[0])
		case "C":
			ds.WirelessProbeCharge = boolPtr(vals[0])
		case "E":
			if len(vals) >= 6 {
				ds.EndstopXMin = boolPtr(vals[0])
				ds.EndstopXMax = boolPtr(vals[1])
				ds.EndstopYMin = boolPtr(vals[2])
				ds.EndstopYMax = boolPtr(vals[3])
				ds.EndstopZMax = boolPtr(vals[4])
				ds.CoverOpen = boolPtr(vals[5])
			}
		case "P":
			ds.ProbeTriggered = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.CalibrateTriggered = boolPtr(vals[1])
			}
		case "A":
			ds.AtcHome = boolPtr(vals[0])
			if len(vals) > 1 {
				ds.ToolSensorTriggered = boolPtr(vals[1])
			}
		case "I":
			ds.EStopTriggered = boolPtr(vals[0])
		case "RSSI":
			ds.RSSI = intPtr(vals[0])
		}
	}

	if matched == 0 {
		return DiagnoseState{}, fmt.Errorf("no valid fields in diagnose report: %q", line)
	}
	return ds, nil
}
