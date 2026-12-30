package install

import "testing"

func TestPath(t *testing.T) {
	const dir = `C:\Users\Jo Doe\AppData\Local\Programs\runwhp\current`
	for _, old := range []string{
		"", ";", ";;", `C:\a`, `C:\a;`, `C:\a;;`, `C:\a;C:\b`, `;C:\a`, `%USERPROFILE%\bin;%PATH2%`,
		`C:\a;"C:\with;semicolon";C:\b`, `C:\a; C:\spaced ;C:\b;`, `"C:\never closed;C:\b`,
		`C:\Users\Jo Doe\AppData\Local\Programs\runwhp\current\sub;C:\Ž`,
	} {
		added, changed := addPath(old, dir)
		if !changed || added[:len(old)] != old {
			t.Errorf("%q became %q", old, added)
		}
		if again, changed := addPath(added, dir); changed && old != `"C:\never closed;C:\b` {
			t.Errorf("%q: added twice: %q", old, again)
		}
		if back, _ := removePath(added, dir); back != old && old != `"C:\never closed;C:\b` {
			t.Errorf("%q came back as %q, from %q", old, back, added)
		}
	}
	for old, want := range map[string]string{
		dir:                        "",
		`C:\a;` + dir + `;C:\b`:    `C:\a;C:\b`,
		dir + `;C:\b`:              `C:\b`,
		`C:\a;"` + dir + `\";C:\b`: `C:\a;C:\b`,
		`c:\users\jo doe\appdata\local/programs/runwhp/current/;C:\b;` + dir: `C:\b`,
	} {
		if same, changed := addPath(old, dir); changed {
			t.Errorf("%q has it already, and became %q", old, same)
		}
		if got, changed := removePath(old, dir); got != want || !changed {
			t.Errorf("%q without it is %q, want %q", old, got, want)
		}
	}
	if got, changed := removePath(`C:\a;C:\b`, dir); changed || got != `C:\a;C:\b` {
		t.Errorf("a PATH without it became %q", got)
	}
	if got, _ := addPath(`C:\a`, `C:\x;y`); got != `C:\a;"C:\x;y"` {
		t.Errorf("a semicolon in the folder: %q", got)
	}
}
