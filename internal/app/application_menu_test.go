package app

import "testing"

func TestParseApplicationMenu(t *testing.T) {
	const groups = `[{"label":"虚拟机","rows":[{"label":"Start","token":1,"key":"\r"}]},{"label":"View","rows":[{}, {"label":"Sidebar","checked":true,"token":2}]},{"label":"Help","rows":[{"label":"Reims-Go"}]}]`
	parsed, err := parseApplicationMenu(groups)
	if err != nil {
		t.Fatal(err)
	}
	if parsed[0].Rows[0].Key != "\r" || !parsed[1].Rows[1].Checked || parsed[2].Rows[0].Token != 0 {
		t.Fatalf("menu snapshot did not keep shortcut, checked state and disabled row: %+v", parsed)
	}
}

func TestParseApplicationMenuRejectsInvalidSnapshots(t *testing.T) {
	for _, snapshot := range []string{
		`null`,
		`[{"label":"VM","rows":[{}]}]`,
		`[{"label":"VM","rows":[{"label":"Start","token":1}]},{"label":"View","rows":[{"label":"Sidebar","token":1}]},{"label":"Help","rows":[{}]}]`,
		`[{"label":"VM","rows":[{"label":"Start","token":1,"key":"q"}]},{"label":"View","rows":[{}]},{"label":"Help","rows":[{}]}]`,
	} {
		if _, err := parseApplicationMenu(snapshot); err == nil {
			t.Errorf("accepted invalid snapshot: %s", snapshot)
		}
	}
}
