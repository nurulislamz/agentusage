package cmd_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nurulislamz/agentusage/cmd"
)

func TestDoctorCommandExecution(t *testing.T) {
	var buf bytes.Buffer
	cmd.RunDoctorDiagnostics(&buf, false)
	output := buf.String()

	if !strings.Contains(output, "agentUsage Doctor") {
		t.Errorf("expected header in doctor output, got:\n%s", output)
	}
	if !strings.Contains(output, "[ OK ] System:") {
		t.Errorf("expected system check in doctor output, got:\n%s", output)
	}
	if !strings.Contains(output, "Result:") {
		t.Errorf("expected result summary in doctor output, got:\n%s", output)
	}
}

func TestDoctorCheckerFormatting(t *testing.T) {
	var buf bytes.Buffer
	d := &cmd.DoctorChecker{Out: &buf}

	d.OK("check 1: %s", "passed")
	d.Info("check 2: %s", "informational")
	d.Warn("check 3: %s", "warning")
	d.Fail("check 4: %s", "failed")

	if d.OKCount != 1 {
		t.Errorf("expected okCount=1, got %d", d.OKCount)
	}
	if d.WarnCount != 1 {
		t.Errorf("expected warnCount=1, got %d", d.WarnCount)
	}
	if d.FailCount != 1 {
		t.Errorf("expected failCount=1, got %d", d.FailCount)
	}

	out := buf.String()
	if !strings.Contains(out, "[ OK ] check 1: passed") {
		t.Errorf("missing [ OK ] format: %s", out)
	}
	if !strings.Contains(out, "[INFO] check 2: informational") {
		t.Errorf("missing [INFO] format: %s", out)
	}
	if !strings.Contains(out, "[WARN] check 3: warning") {
		t.Errorf("missing [WARN] format: %s", out)
	}
	if !strings.Contains(out, "[FAIL] check 4: failed") {
		t.Errorf("missing [FAIL] format: %s", out)
	}
}

func TestFormatFileSize(t *testing.T) {
	tests := []struct {
		bytes    int64
		expected string
	}{
		{500, "500 B"},
		{1024, "1.0 KB"},
		{1024 * 1024, "1.0 MB"},
		{5 * 1024 * 1024, "5.0 MB"},
	}

	for _, tt := range tests {
		got := cmd.FormatFileSize(tt.bytes)
		if got != tt.expected {
			t.Errorf("formatFileSize(%d) = %q, expected %q", tt.bytes, got, tt.expected)
		}
	}
}

func TestDoctorDiagnostics_DoesNotCheckStatuslineOrTmux(t *testing.T) {
	var buf bytes.Buffer
	cmd.RunDoctorDiagnostics(&buf, false)
	output := buf.String()

	if strings.Contains(output, "Statusline") {
		t.Errorf("doctor output should not contain Statusline check, got:\n%s", output)
	}
	if strings.Contains(output, "tmux Integration") {
		t.Errorf("doctor output should not contain tmux Integration check, got:\n%s", output)
	}
}

func TestDoctorCommand_DetectFlag(t *testing.T) {
	command := cmd.NewDoctorCommand()
	var buf bytes.Buffer
	command.SetOut(&buf)
	command.SetArgs([]string{"--detect"})

	if err := command.Execute(); err != nil {
		t.Fatalf("unexpected error running doctor --detect: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "Tools detected:") {
		t.Errorf("expected 'Tools detected:' in doctor --detect output, got:\n%s", out)
	}
	if !strings.Contains(out, "Accounts detected:") {
		t.Errorf("expected 'Accounts detected:' in doctor --detect output, got:\n%s", out)
	}
}
