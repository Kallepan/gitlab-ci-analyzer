package xray

import (
	"bytes"
	"strings"
	"testing"

	"gitlab-ci-analyzer/internal/gitlab"
)

func TestParseTrace_ANSISectionsNestedAndUnclosed(t *testing.T) {
	trace := strings.Join([]string{
		"\x1b[0KRunning with gitlab-runner 19.0.0\n",
		"section_start:1000:prepare_executor\r\x1b[0KPreparing the executor\n",
		"section_end:1005:prepare_executor\r\x1b[0K",
		"section_start:1005:step_script[collapsed=true]\r\x1b[0K$ go test ./...\n",
		"section_start:1007:custom_substep\r\x1b[0Krunning sub-task\n",
		"section_end:1012:custom_substep\r\x1b[0K\n",
		"section_end:1025:step_script\r\x1b[0K\n",
		// Clock skew (end < start) should clamp to 0.
		"section_start:1030:archive_cache\r\x1b[0K",
		"section_end:1028:archive_cache\r\x1b[0K\n",
		// Unclosed section simulating a canceled job.
		"section_start:1035:cleanup_file_variables\r\x1b[0K",
		"some trailing line\n",
	}, "")

	res, err := ParseTrace(strings.NewReader(trace))
	if err != nil {
		t.Fatalf("ParseTrace: %v", err)
	}
	if res.MarkersFound != 9 {
		t.Fatalf("MarkersFound = %d, want 9", res.MarkersFound)
	}
	if len(res.Sections) != 5 {
		t.Fatalf("len(Sections) = %d, want 5 (%+v)", len(res.Sections), res.Sections)
	}

	// Verify nested section does not double-count in BuildJobBreakdown phases.
	job := gitlab.Job{
		ID:             101,
		Name:           "unit-tests",
		Stage:          "test",
		Status:         "canceled",
		CreatedAt:      "2026-12-24T10:00:00Z",
		StartedAt:      "2026-12-24T10:00:04Z",
		FinishedAt:     "1970-01-01T00:17:20Z", // Unix 1040 -> unclosed cleanup = 5s
		QueuedDuration: 4,
		Duration:       40,
	}
	bd := BuildJobBreakdown(job, res, true, "")
	if bd.QueueSeconds != 4 || bd.DurationSeconds != 40 || bd.TotalSeconds != 44 {
		t.Fatalf("unexpected totals: queue=%v dur=%v total=%v", bd.QueueSeconds, bd.DurationSeconds, bd.TotalSeconds)
	}

	// Top-level sections: prepare_executor(5) + step_script(20) + archive_cache(0) + cleanup(5) = 30s
	// Unattributed should be 40 - 30 = 10s (nested custom_substep of 5s NOT double-counted).
	if bd.UnattributedSeconds != 10 {
		t.Fatalf("UnattributedSeconds = %v, want 10 (phases=%+v sections=%+v)", bd.UnattributedSeconds, bd.Phases, bd.Sections)
	}
	foundUnclosed := false
	for _, s := range bd.Sections {
		if s.Name == "cleanup_file_variables" && s.Unclosed && s.DurationSeconds == 5 {
			foundUnclosed = true
		}
	}
	if !foundUnclosed {
		t.Fatalf("expected unclosed cleanup_file_variables with duration 5s, got %+v", bd.Sections)
	}
}

func TestParseTrace_LongLineOver128KB(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("section_start:100:step_script\r\x1b[0K\n")
	buf.Write(bytes.Repeat([]byte("A"), 200*1024))
	buf.WriteString("\nsection_end:115:step_script\r\x1b[0K\n")

	res, err := ParseTrace(&buf)
	if err != nil {
		t.Fatalf("ParseTrace failed on long line: %v", err)
	}
	if len(res.Sections) != 1 || res.Sections[0].DurationSeconds != 15 {
		t.Fatalf("unexpected sections after long line: %+v", res.Sections)
	}
}

func TestParseTrace_GitLabRunnerTimestampPrefix(t *testing.T) {
	trace := strings.Join([]string{
		"2026-12-27T11:05:10.123456Z 00O Running with gitlab-runner 19.1.0\n",
		"2026-12-27T11:05:12.123456Z 00O section_start:1798369512:prepare_executor[collapsed=true]\r\x1b[0KPreparing executor\n",
		"2026-12-27T11:05:16.123456Z 00O+section_end:1798369516:prepare_executor\r\x1b[0K",
		"2026-12-27T11:05:16.200000Z 00O section_start:1798369516:step_script\r\x1b[0K$ buildkit\n",
		"2026-12-27T11:05:25.200000Z 00O section_end:1798369525:step_script\r\x1b[0K\n",
		"2026-12-27T11:05:25.300000Z 00O section_start:1798369525:cleanup_file_variables\r\x1b[0Ksection_end:1798369526:cleanup_file_variables\r\x1b[0K\n",
	}, "")

	res, err := ParseTrace(strings.NewReader(trace))
	if err != nil {
		t.Fatalf("ParseTrace: %v", err)
	}
	if res.MarkersFound != 6 {
		t.Fatalf("MarkersFound = %d, want 6", res.MarkersFound)
	}
	if len(res.Sections) != 3 {
		t.Fatalf("len(Sections) = %d, want 3 (%+v)", len(res.Sections), res.Sections)
	}
	if res.Sections[0].Name != "prepare_executor" || res.Sections[0].DurationSeconds != 4 {
		t.Errorf("unexpected prepare_executor: %+v", res.Sections[0])
	}
	if res.Sections[1].Name != "step_script" || res.Sections[1].DurationSeconds != 9 {
		t.Errorf("unexpected step_script: %+v", res.Sections[1])
	}
	if res.Sections[2].Name != "cleanup_file_variables" || res.Sections[2].DurationSeconds != 1 {
		t.Errorf("unexpected cleanup_file_variables: %+v", res.Sections[2])
	}
}
