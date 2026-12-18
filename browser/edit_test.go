//go:build windows || linux

package browser

import (
	"slices"
	"testing"
)

func TestCtrlEditing(t *testing.T) {
	for key, cmd := range map[string]string{"a": "selectAll", "c": "copy", "v": "paste", "x": "cut", "z": "undo"} {
		in := ViewInput{Kind: InputKeyDown, Key: key, Modifiers: ModifierCtrl}
		if got := keyEvent(in); got.Text != "" || !slices.Equal(got.Commands, []string{cmd}) {
			t.Errorf("Ctrl+%s: %+v", key, got)
		}
		in.Kind = InputKeyUp
		if len(keyEvent(in).Commands) != 0 {
			t.Errorf("Ctrl+%s repeated on release", key)
		}
		in.Kind = InputKeyDown
		in.Modifiers |= ModifierAlt
		if len(keyEvent(in).Commands) != 0 {
			t.Errorf("Ctrl+Alt+%s triggered a command", key)
		}
	}
}
