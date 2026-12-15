package devicewire

const (
	ToolPhoneActionPrepare  = "phone_action_prepare"
	ToolPhoneActionCommit   = "phone_action_commit"
	ToolPhoneListDevices    = "phone_list_devices"
	ToolPhoneScreenshot     = "phone_screenshot"
	ToolPhoneUITree         = "phone_ui_tree"
	ToolPhoneTap            = "phone_tap"
	ToolPhoneLongPress      = "phone_long_press"
	ToolPhoneSwipe          = "phone_swipe"
	ToolPhoneTypeText       = "phone_type_text"
	ToolPhonePressKey       = "phone_press_key"
	ToolPhoneLaunchApp      = "phone_launch_app"
	ToolPhoneInstallPrepare = "phone_install_prepare"
	ToolPhoneInstallCommit  = "phone_install_commit"
	ToolPhoneOpenURL        = "phone_open_url"
)

// Screenshots are MCP image content in the screen's coordinate system.
const (
	PhoneScreenshotPNG  = "image/png"
	PhoneScreenshotJPEG = "image/jpeg"
)

type PhoneDeviceArgs struct {
	Serial string `json:"serial,omitempty" jsonschema:"Required on the first action when multiple phones are connected."`
}

type PhonePoint struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Bounds use screen pixels, with exclusive right and bottom edges.
type PhoneBounds struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
}

type PhoneTapArgs struct {
	PhoneDeviceArgs
	ElementID string      `json:"element_id,omitempty" jsonschema:"An element ID from phone_ui_tree. Supply either element_id or point."`
	Point     *PhonePoint `json:"point,omitempty"`
}

type PhoneLongPressArgs struct {
	PhoneTapArgs
	DurationMS int `json:"duration_ms,omitempty"`
}

type PhoneSwipeArgs struct {
	PhoneDeviceArgs
	From       PhonePoint `json:"from"`
	To         PhonePoint `json:"to"`
	DurationMS int        `json:"duration_ms,omitempty"`
}

type PhoneTypeTextArgs struct {
	PhoneDeviceArgs
	Text string `json:"text"`
}

type PhonePressKeyArgs struct {
	PhoneDeviceArgs
	Key string `json:"key" jsonschema:"One of back, home, enter, backspace, tab, escape, up, down, left, right, volume_up, volume_down."`
}

type PhoneLaunchAppArgs struct {
	PhoneDeviceArgs
	AppID string `json:"app_id"`
}

type PhoneURLArgs struct {
	PhoneDeviceArgs
	URL string `json:"url"`
}

type PhoneActionPrepareArgs struct {
	PhoneDeviceArgs
	Screen      string `json:"screen"`
	ImageSHA256 string `json:"image_sha256,omitempty"`
	Action      string `json:"action"`
	ElementID   string `json:"element_id,omitempty"`
	Value       string `json:"value,omitempty"`
}

type PhonePreparedAction struct {
	Serial string `json:"serial"`
	ID     string `json:"prepared_id"`
}

type PhonePreparedInstall struct {
	Serial       string   `json:"serial"`
	ID           string   `json:"prepared_id"`
	Package      string   `json:"package"`
	Version      string   `json:"version"`
	SignerSHA256 []string `json:"signer_sha256"`
	FileSHA256   string   `json:"file_sha256"`
}

type PhoneCommitArgs struct {
	PhoneDeviceArgs
	ID string `json:"prepared_id"`
}

type PhoneDevice struct {
	Serial string `json:"serial"`
	Name   string `json:"name,omitempty"`
}

type PhoneDeviceList struct {
	Devices []PhoneDevice `json:"devices"`
}

type PhoneElement struct {
	ID            string      `json:"id"`
	Package       string      `json:"package,omitempty"`
	Focused       bool        `json:"focused,omitempty"`
	LongClickable bool        `json:"long_clickable,omitempty"`
	ParentID      string      `json:"parent_id,omitempty"`
	Role          string      `json:"role,omitempty"`
	Text          string      `json:"text,omitempty"`
	Label         string      `json:"label,omitempty"`
	ViewID        string      `json:"view_id,omitempty"`
	Bounds        PhoneBounds `json:"bounds"`
	Enabled       bool        `json:"enabled"`
	Tappable      bool        `json:"tappable,omitempty"`
	Scrollable    bool        `json:"scrollable,omitempty"`
	Checked       *bool       `json:"checked,omitempty"`
}

type PhoneTree struct {
	Screen    string         `json:"screen"`
	Serial    string         `json:"serial"`
	Visual    bool           `json:"visual,omitempty"`
	Elements  []PhoneElement `json:"elements"`
	Truncated bool           `json:"truncated"`
}

type PhoneActionResult struct {
	Serial string `json:"serial"`
}

type PhoneErrorCode string

const (
	PhoneInvalidArguments PhoneErrorCode = "invalid_arguments"
	PhoneDriverMissing    PhoneErrorCode = "driver_missing"
	PhoneDeviceNotFound   PhoneErrorCode = "device_not_found"
	PhoneSerialRequired   PhoneErrorCode = "serial_required"
	PhoneElementNotFound  PhoneErrorCode = "element_not_found"
	PhoneInputUnavailable PhoneErrorCode = "input_unavailable"
	PhoneSizeLimit        PhoneErrorCode = "size_limit"
	PhoneActionFailed     PhoneErrorCode = "action_failed"
	PhoneScreenAsleep     PhoneErrorCode = "screen_asleep"
	PhoneScreenUnreadable PhoneErrorCode = "screen_unreadable"
	PhoneLocked           PhoneErrorCode = "locked"
	PhoneAppUnavailable   PhoneErrorCode = "app_unavailable"
)

// PhoneErrorCause is a fixed diagnostic value. Device output never goes on the wire.
type PhoneErrorCause string

const (
	PhoneCauseEmptyDump     PhoneErrorCause = "empty_dump"
	PhoneCauseNullRoot      PhoneErrorCause = "null_root"
	PhoneCauseIdleTimeout   PhoneErrorCause = "idle_timeout"
	PhoneCauseInvalidXML    PhoneErrorCause = "invalid_xml"
	PhoneCauseADBFailed     PhoneErrorCause = "adb_failed"
	PhoneCauseKilled        PhoneErrorCause = "killed"
	PhoneCauseIntentUnknown PhoneErrorCause = "intent_unresolved"
)

// PhoneError is the JSON text in a failed tool result. Lease conflicts use RPCDeviceBusy.
type PhoneError struct {
	Code    PhoneErrorCode  `json:"code"`
	Message string          `json:"message"`
	Cause   PhoneErrorCause `json:"cause,omitempty"`
}

func (e *PhoneError) Error() string { return e.Message }
