package platform

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func decodeUTF16LE(t *testing.T, b []byte) string {
	t.Helper()
	if len(b) < 2 || binary.LittleEndian.Uint16(b) != 0xFEFF || len(b)%2 != 0 {
		t.Fatalf("not BOM-prefixed UTF-16LE (len %d)", len(b))
	}
	units := make([]uint16, (len(b)-2)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[2+2*i:])
	}
	return string(utf16.Decode(units))
}

func TestRenderTask(t *testing.T) {
	doc, err := renderTask(Task{
		Name:        "homecloud-agent",
		Description: "homecloud <agent> & friends",
		Executable:  `C:\Users\me\AppData\Local\Programs\homecloud\homecloud-agent.exe`,
		Args:        []string{"--config", `C:\Users\me\App Data\homecloud\config.toml`},
		WorkingDir:  `C:\Users\me\AppData\Local\Programs\homecloud`,
	}, "S-1-5-21-1-2-3-1001", `HOST\me`)
	if err != nil {
		t.Fatal(err)
	}
	xml := decodeUTF16LE(t, doc)
	for _, want := range []string{
		`<?xml version="1.0" encoding="UTF-16"?>`,
		`<Task version="1.3" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">`,
		`<URI>\homecloud-agent</URI>`,
		`<Description>homecloud &lt;agent&gt; &amp; friends</Description>`,
		`<UserId>S-1-5-21-1-2-3-1001</UserId>`,
		`<LogonType>InteractiveToken</LogonType>`,
		`<RunLevel>LeastPrivilege</RunLevel>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>`,
		// Task Scheduler does not restart a program that exited with an
		// error, so the trigger's repetition brings an ended agent back.
		"<LogonTrigger>\n      <Repetition>\n        <Interval>PT5M</Interval>\n      </Repetition>\n      <UserId>HOST\\me</UserId>",
		`<Actions Context="Author">`,
		`<Command>C:\Users\me\AppData\Local\Programs\homecloud\homecloud-agent.exe</Command>`,
		// Each argument is quoted the way Windows parses a command line.
		`<Arguments>--config &#34;C:\Users\me\App Data\homecloud\config.toml&#34;</Arguments>`,
	} {
		if !strings.Contains(xml, want) {
			t.Errorf("task xml missing %s\n%s", want, xml)
		}
	}
}

func TestRenderTaskRejectsRelativePaths(t *testing.T) {
	if _, err := renderTask(Task{Executable: "homecloud-agent.exe", WorkingDir: `C:\x`}, "S-1", `H\u`); err == nil {
		t.Fatal("want error for relative executable")
	}
	if _, err := renderTask(Task{Executable: `C:\x\a.exe`, WorkingDir: `C:\x`, Every: 30 * time.Second}, "S-1", `H\u`); err == nil {
		t.Fatal("want error for an interval under a minute")
	}
}

func TestRenderPeriodicTask(t *testing.T) {
	doc, err := renderTask(Task{
		Name:       "homecloud-iphone-push",
		Executable: `C:\Programs\homecloud\homecloud.exe`,
		Args:       []string{"iphone", "push"},
		WorkingDir: `C:\Programs\homecloud`,
		Every:      time.Hour,
	}, "S-1-5-21-1-2-3-1001", `HOST\me`)
	if err != nil {
		t.Fatal(err)
	}
	xml := decodeUTF16LE(t, doc)
	// Repetition (triggerBaseType) must come before UserId (logonTriggerType).
	if !strings.Contains(xml, "<LogonTrigger>\n      <Repetition>\n        <Interval>PT60M</Interval>\n      </Repetition>\n      <UserId>HOST\\me</UserId>") {
		t.Fatalf("periodic trigger:\n%s", xml)
	}
}

func TestCurrentUser(t *testing.T) {
	sid, name, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sid, "S-1-") || !strings.Contains(name, `\`) {
		t.Fatalf("currentUser = %q, %q", sid, name)
	}
}
