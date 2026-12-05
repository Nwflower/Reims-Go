package app

import "testing"

const standardMenuFixture = `,"standard":{"edit":"编辑","window":"窗口","speech":"朗读","hide:":"隐藏 Reims-Go","Quit":"退出 Reims-Go"}`

func TestParseApplicationMenu(t *testing.T) {
	const groups = `[{"label":"虚拟机","rows":[{"label":"Start","token":1,"key":"\r"}]},{"label":"View","rows":[{}, {"label":"Sidebar","checked":true,"token":2}]},{"label":"Help","rows":[{"label":"Reims-Go"}]}]`
	parsed, err := parseApplicationMenu(`{"groups":` + groups + standardMenuFixture + `}`)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Groups[0].Rows[0].Key != "\r" || !parsed.Groups[1].Rows[1].Checked || parsed.Groups[2].Rows[0].Token != 0 {
		t.Fatalf("menu snapshot did not keep shortcut, checked state and disabled row: %+v", parsed)
	}
	if parsed.Standard["edit"] != "编辑" || parsed.Standard["Quit"] != "退出 Reims-Go" {
		t.Fatalf("menu snapshot did not keep localized standard items: %+v", parsed.Standard)
	}
}

func TestParseApplicationMenuRejectsInvalidSnapshots(t *testing.T) {
	for _, groups := range []string{
		`null`,
		`[{"label":"VM","rows":[{}]}]`,
		`[{"label":"VM","rows":[{"label":"Start","token":1}]},{"label":"View","rows":[{"label":"Sidebar","token":1}]},{"label":"Help","rows":[{}]}]`,
		`[{"label":"VM","rows":[{"label":"Start","token":1,"key":"q"}]},{"label":"View","rows":[{}]},{"label":"Help","rows":[{}]}]`,
	} {
		if _, err := parseApplicationMenu(`{"groups":` + groups + standardMenuFixture + `}`); err == nil {
			t.Errorf("accepted invalid groups: %s", groups)
		}
	}
	if _, err := parseApplicationMenu(`{"groups":[{"label":"VM","rows":[{}]},{"label":"View","rows":[{}]},{"label":"Help","rows":[{}]}]}`); err == nil {
		t.Error("accepted missing standard menu labels")
	}
}
