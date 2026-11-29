//go:build windows

package main

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestDaemonTaskXML(t *testing.T) {
	type task struct {
		Triggers struct {
			Boot  []struct{} `xml:"BootTrigger"`
			Logon []struct {
				UserID string `xml:"UserId"`
			} `xml:"LogonTrigger"`
		}
		Principal struct {
			UserID    string `xml:"UserId"`
			LogonType string
			RunLevel  string
		} `xml:"Principals>Principal"`
		Settings struct {
			ExecutionTimeLimit         string
			MultipleInstancesPolicy    string
			DisallowStartIfOnBatteries bool
			StopIfGoingOnBatteries     bool
			Priority                   int
		}
		Exec struct {
			Command, Arguments, WorkingDirectory string
		} `xml:"Actions>Exec"`
	}
	for _, c := range []struct {
		tier, logonType string
		boot            int
	}{{tierS4U, "S4U", 1}, {tierLogon, "InteractiveToken", 0}} {
		data := daemonTaskXML(c.tier, "S-1-5-21-1-2-3-1002", `C:\Tools & Co\runwhp.exe`, `E:\a store`)
		if !bytes.HasPrefix(data, []byte{0xff, 0xfe}) || len(data)%2 != 0 {
			t.Fatalf("%s: not UTF-16 with a byte order mark", c.tier)
		}
		u := make([]uint16, (len(data)-2)/2)
		for i := range u {
			u[i] = uint16(data[2+2*i]) | uint16(data[3+2*i])<<8
		}
		text := string(utf16.Decode(u))
		if !strings.HasPrefix(text, `<?xml version="1.0" encoding="UTF-16"?>`+"\r\n") || strings.Contains(strings.ReplaceAll(text, "\r\n", ""), "\n") {
			t.Errorf("%s: declaration or line ends: %q", c.tier, text[:60])
		}
		var got task
		// encoding/xml reads UTF-8: the declaration is dropped.
		body := text[strings.Index(text, "\n")+1:]
		if err := xml.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("%s: %v", c.tier, err)
		}
		if got.Principal.LogonType != c.logonType || got.Principal.UserID != "S-1-5-21-1-2-3-1002" || got.Principal.RunLevel != "LeastPrivilege" {
			t.Errorf("%s: principal %+v", c.tier, got.Principal)
		}
		if len(got.Triggers.Boot) != c.boot || len(got.Triggers.Logon) != 1 || got.Triggers.Logon[0].UserID != "S-1-5-21-1-2-3-1002" {
			t.Errorf("%s: triggers %+v", c.tier, got.Triggers)
		}
		if s := got.Settings; s.ExecutionTimeLimit != "PT0S" || s.MultipleInstancesPolicy != "IgnoreNew" || s.DisallowStartIfOnBatteries || s.StopIfGoingOnBatteries || s.Priority != 5 {
			t.Errorf("%s: settings %+v", c.tier, s)
		}
		if e := got.Exec; e.Command != `C:\Tools & Co\runwhp.exe` || e.Arguments != `daemon serve --task --root "E:\a store"` || e.WorkingDirectory != `E:\a store` {
			t.Errorf("%s: action %+v", c.tier, e)
		}
	}
}

func TestSpawnable(t *testing.T) {
	for _, c := range []struct {
		exe  string
		args []string
		ok   bool
	}{
		{`C:\bin\runwhp.exe`, []string{"__supervise", "--ready", "8", "abc"}, true},
		{`C:\bin\RUNWHP.EXE`, []string{"docker-api", "serve", "--ready", "8"}, true},
		{`C:\bin\runwhp-compose.exe`, []string{"__supervise", "abc"}, true},
		{`runwhp.exe`, []string{"__supervise", "abc"}, false},
		{`C:\bin\cmd.exe`, []string{"__supervise"}, false},
		{`C:\bin\runwhp.exe`, []string{"run", "alpine"}, false},
		{`C:\bin\runwhp.exe`, []string{"docker-api", "start"}, false},
		{`C:\bin\runwhp.exe`, nil, false},
	} {
		if err := spawnable(spawnRequest{Exe: c.exe, Args: c.args}); (err == nil) != c.ok {
			t.Errorf("%s %v: %v", c.exe, c.args, err)
		}
	}
}
