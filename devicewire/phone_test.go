package devicewire_test

import (
	"encoding/json"
	"testing"

	"github.com/plori-ai/plori-device/devicewire"
)

func TestPhoneTargetWireFormat(t *testing.T) {
	reply := `{"elements":[{"id":"save","parent_id":"form","role":"Button","label":"Save","bounds":{"left":8,"top":16,"right":80,"bottom":40},"enabled":true,"tappable":true}],"truncated":false}`
	var tree devicewire.PhoneTree
	if err := json.Unmarshal([]byte(reply), &tree); err != nil {
		t.Fatal(err)
	}
	if len(tree.Elements) != 1 {
		t.Fatalf("elements = %v", tree.Elements)
	}
	element := tree.Elements[0]
	if element.ParentID != "form" || !element.Tappable || element.Bounds.Right != 80 {
		t.Fatalf("element = %+v", element)
	}
	args := devicewire.PhoneTapArgs{PhoneDeviceArgs: devicewire.PhoneDeviceArgs{Serial: "test-phone"}, ElementID: element.ID}
	data, err := json.Marshal(args)
	if err != nil || string(data) != `{"serial":"test-phone","element_id":"save"}` {
		t.Fatalf("tap arguments = %s, %v", data, err)
	}
}
