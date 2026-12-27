package xray

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// ParserVersion is stored alongside cached job_timings rows so future parser
// improvements lazily re-fetch and re-parse traces when revisited (ADR-0005).
const ParserVersion = 2

const (
	streamBufSize   = 64 * 1024
	maxSegmentBytes = 4096
)

var (
	ansiCSIRegex  = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	sectionMarker = regexp.MustCompile(`(section_start|section_end):(\d+):([^\s\[\x1b\r\n]+)`)
)

// RawSection captures a single GitLab Runner section parsed from a trace stream.
type RawSection struct {
	Name            string
	StartTS         int64
	EndTS           int64
	DurationSeconds float64
	Unclosed        bool
	Depth           int
}

// TraceResult summarizes the streaming parse of a job trace. Raw log lines are discarded.
type TraceResult struct {
	Sections     []RawSection
	BytesRead    int64
	MarkersFound int
	LastTS       int64
}

type openSection struct {
	name    string
	startTS int64
	depth   int
}

// ParseTrace streams r in O(1) memory per job, extracting GitLab Runner
// section_start / section_end timestamps while discarding raw log content.
func ParseTrace(r io.Reader) (*TraceResult, error) {
	br := bufio.NewReaderSize(r, streamBufSize)
	res := &TraceResult{
		Sections: make([]RawSection, 0, 16),
	}

	stack := make([]openSection, 0, 8)
	seg := make([]byte, 0, 256)
	overflow := false

	processSegment := func(raw []byte, wasOverflow bool) {
		if wasOverflow || len(raw) == 0 {
			return
		}
		if !bytes.Contains(raw, []byte("section_")) {
			return
		}
		cleaned := ansiCSIRegex.ReplaceAllString(string(raw), "")
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			return
		}
		matches := sectionMarker.FindAllStringSubmatch(cleaned, -1)
		if len(matches) == 0 {
			return
		}
		for _, m := range matches {
			kind := m[1]
			ts, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				continue
			}
			name := m[3]
			res.MarkersFound++
			if ts > res.LastTS {
				res.LastTS = ts
			}

			if kind == "section_start" {
				stack = append(stack, openSection{
					name:    name,
					startTS: ts,
					depth:   len(stack),
				})
				continue
			}

			// section_end: match the innermost open section with the same name.
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].name != name {
					continue
				}
				open := stack[i]
				dur := float64(ts - open.startTS)
				if dur < 0 {
					dur = 0
				}
				res.Sections = append(res.Sections, RawSection{
					Name:            open.name,
					StartTS:         open.startTS,
					EndTS:           ts,
					DurationSeconds: dur,
					Depth:           open.depth,
				})
				// Close any unclosed inner sections before removing the matched parent.
				for j := len(stack) - 1; j > i; j-- {
					inner := stack[j]
					innerDur := float64(ts - inner.startTS)
					if innerDur < 0 {
						innerDur = 0
					}
					res.Sections = append(res.Sections, RawSection{
						Name:            inner.name,
						StartTS:         inner.startTS,
						EndTS:           ts,
						DurationSeconds: innerDur,
						Unclosed:        true,
						Depth:           inner.depth,
					})
				}
				stack = stack[:i]
				break
			}
		}
	}

	buf := make([]byte, 32*1024)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			res.BytesRead += int64(n)
			for _, b := range buf[:n] {
				if b == '\n' || b == '\r' {
					processSegment(seg, overflow)
					seg = seg[:0]
					overflow = false
					continue
				}
				if !overflow {
					if len(seg) < maxSegmentBytes {
						seg = append(seg, b)
					} else {
						overflow = true
						seg = seg[:0]
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}

	// Flush trailing segment if the trace did not end with a newline.
	processSegment(seg, overflow)

	// Mark any remaining open sections as unclosed using LastTS as provisional end.
	for _, open := range stack {
		endTS := res.LastTS
		if endTS < open.startTS {
			endTS = open.startTS
		}
		res.Sections = append(res.Sections, RawSection{
			Name:            open.name,
			StartTS:         open.startTS,
			EndTS:           endTS,
			DurationSeconds: float64(endTS - open.startTS),
			Unclosed:        true,
			Depth:           open.depth,
		})
	}

	return res, nil
}
