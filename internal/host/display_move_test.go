package host

import "testing"

func TestFindDisplayByName(t *testing.T) {
	displays := []DisplayInfo{{Name: "DISPLAY2"}, {Name: "DISPLAY1", Primary: true}}
	for _, name := range []string{"", "Auto", "PRIMARY", "display1"} {
		if display, ok := FindDisplayByName(displays, name); !ok || display == nil || display.Name != "DISPLAY1" {
			t.Fatalf("FindDisplayByName(%q) = %+v, %t", name, display, ok)
		}
	}
	display, ok := FindDisplayByName(displays, "display2")
	if !ok || display == nil || display.Name != "DISPLAY2" {
		t.Fatalf("secondary display = %+v, %t", display, ok)
	}
	display.Name = "changed"
	if displays[0].Name != "DISPLAY2" {
		t.Fatal("lookup returned a pointer into the original slice")
	}
	if display, ok := FindDisplayByName(displays, "missing"); ok || display != nil {
		t.Fatalf("missing display = %+v, %t", display, ok)
	}
	if display, ok := FindDisplayByName(nil, "auto"); !ok || display != nil {
		t.Fatalf("default with no displays = %+v, %t", display, ok)
	}
}
