package overlay

// Mode selects the visual and interactive state of the native-mode overlay.
type Mode uint8

const (
	ModeHidden Mode = iota
	ModeProgress
	ModeExitPrompt
	ModePreFrameEscape
	ModeForceConfirm
)

// Action is a user decision emitted from an interactive overlay card.
type Action string

const (
	ActionNone         Action = ""
	ActionShutdown     Action = "shutdown"
	ActionSuspend      Action = "suspend"
	ActionPark         Action = "park"
	ActionCancel       Action = "cancel"
	ActionContinueWait Action = "continue_wait"
	ActionForceStop    Action = "force_stop"
)

// KeyEvent abstracts keyboard navigation inputs delivered to the card.
type KeyEvent uint8

const (
	KeyTab KeyEvent = iota + 1
	KeyLeft
	KeyRight
	KeyEnter
	KeySpace
	KeyEscape
)

// ActionEvent binds a user-triggered overlay action to the exact immutable
// SessionGen displayed on the card at the instant the key/click was captured.
type ActionEvent struct {
	Action     Action
	SessionGen uint64
}

// Button describes one interactive button rendered on the centered card.
type Button struct {
	Label   string
	Action  Action
	Enabled bool
	Primary bool
	Danger  bool
}

// SuspendOption configures honest capability-gated presentation of the suspend button.
type SuspendOption struct {
	PersistentSupported bool
	ParkSupported       bool
	DisabledReason      string
}

// CardState holds the complete platform-independent state of the overlay card.
type CardState struct {
	Mode          Mode
	SessionGen    uint64
	Title         string
	Detail        string
	ProgressPct   int // 0..100 in ModeProgress
	Buttons       []Button
	FocusIndex    int
	SuspendNotice string
}

// NewProgressCard builds a non-interactive stage progress card.
func NewProgressCard(title, detail string, pct int) CardState {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return CardState{
		Mode:        ModeProgress,
		Title:       title,
		Detail:      detail,
		ProgressPct: pct,
	}
}

// NewExitPromptCard builds the 3-button exit card (退出 / 挂起 / 取消) with
// honest capability gating for persistent suspend vs background park.
func NewExitPromptCard(vmName string, suspendOpt SuspendOption) CardState {
	suspendBtn := Button{Label: "挂起", Action: ActionSuspend, Enabled: false}
	notice := suspendOpt.DisabledReason
	switch {
	case suspendOpt.PersistentSupported:
		suspendBtn = Button{Label: "挂起", Action: ActionSuspend, Enabled: true}
		notice = ""
	case suspendOpt.ParkSupported:
		suspendBtn = Button{Label: "暂停到后台 (Park)", Action: ActionPark, Enabled: true}
		if notice == "" {
			notice = "当前 GPU 驱动暂不支持掉电持久挂起，仅支持后台暂停"
		}
	default:
		if notice == "" {
			notice = "当前运行时不支持持久挂起"
		}
	}
	return CardState{
		Mode:          ModeExitPrompt,
		Title:         "退出原生模式 · " + vmName,
		Detail:        "请选择退出方式（按 Esc 取消并返回客体）",
		SuspendNotice: notice,
		Buttons: []Button{
			{Label: "退出", Action: ActionShutdown, Enabled: true, Primary: true},
			suspendBtn,
			{Label: "取消", Action: ActionCancel, Enabled: true},
		},
		FocusIndex: 0,
	}
}

// NewPreFrameEscapeCard builds the pre-first-frame escape card. Pressing Esc
// or clicking Continue returns ONLY to WaitFirstFrame and NEVER bypasses the
// FirstFrameGate into ActiveGuest (native-mode-windows-v1.md §4.3).
// When allowForceStop is true (control disconnected or ACPI already attempted),
// the secondary button offers explicit force-stop confirmation.
func NewPreFrameEscapeCard(vmName, reason string, allowForceStop bool) CardState {
	second := Button{Label: "优雅退出", Action: ActionShutdown, Enabled: true}
	if allowForceStop {
		second = Button{Label: "确认强停", Action: ActionForceStop, Enabled: true, Danger: true}
	}
	return CardState{
		Mode:   ModePreFrameEscape,
		Title:  "首帧等待超时 · " + vmName,
		Detail: reason,
		Buttons: []Button{
			{Label: "继续等待", Action: ActionContinueWait, Enabled: true, Primary: true},
			second,
		},
		FocusIndex: 0,
	}
}

// NewForceConfirmCard builds the explicit force-stop confirmation card after
// ACPI graceful shutdown timed out or became indeterminate.
func NewForceConfirmCard(vmName, detail string) CardState {
	return CardState{
		Mode:   ModeForceConfirm,
		Title:  "优雅关机超时 · " + vmName,
		Detail: detail,
		Buttons: []Button{
			{Label: "继续等待", Action: ActionContinueWait, Enabled: true, Primary: true},
			{Label: "确认强停", Action: ActionForceStop, Enabled: true, Danger: true},
		},
		FocusIndex: 0,
	}
}

// HandleKey processes keyboard navigation and returns the triggered Action.
func (c *CardState) HandleKey(key KeyEvent) Action {
	if c == nil || len(c.Buttons) == 0 {
		return ActionNone
	}
	switch key {
	case KeyTab, KeyRight:
		c.moveFocus(1)
		return ActionNone
	case KeyLeft:
		c.moveFocus(-1)
		return ActionNone
	case KeyEnter, KeySpace:
		if c.FocusIndex >= 0 && c.FocusIndex < len(c.Buttons) && c.Buttons[c.FocusIndex].Enabled {
			return c.Buttons[c.FocusIndex].Action
		}
		return ActionNone
	case KeyEscape:
		switch c.Mode {
		case ModeExitPrompt:
			return ActionCancel
		case ModePreFrameEscape, ModeForceConfirm:
			// Esc before first frame or on force-confirm NEVER bypasses gates
			// into ActiveGuest and NEVER triggers force stop.
			return ActionContinueWait
		default:
			return ActionNone
		}
	default:
		return ActionNone
	}
}

func (c *CardState) moveFocus(delta int) {
	n := len(c.Buttons)
	if n == 0 {
		return
	}
	idx := c.FocusIndex
	for i := 0; i < n; i++ {
		idx = (idx + delta + n) % n
		if c.Buttons[idx].Enabled {
			c.FocusIndex = idx
			return
		}
	}
}
