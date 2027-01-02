package pluginproto

const (
	ConsoleBatchVersion = 1
	NormalizedExtent    = 1000000
	Released            = "released"
	InstanceEnded       = "instance_ended"
	ReleaseUnconfirmed  = "release_unconfirmed"
)

// ConsoleBatchParams v1 accepts up to 32 steps and eight captures. A batch
// must balance all held inputs. The two-second session reserves its last
// 200 ms for cleanup. Explicit delays must total less than 1800 ms.
// Completed steps are never rolled back.
type ConsoleBatchParams struct {
	Version int           `json:"version"`
	VM      string        `json:"vm"`
	Steps   []ConsoleStep `json:"steps"`
}

// ConsoleStep.Action is mouse_move, mouse_down, mouse_up, click, double_click,
// drag (X,Y to ToX,ToY), scroll, key, key_down, key_up, wait or capture.
// DurationMS sets the wait or press duration. Captures default to native size.
// Source coordinates use native pixels, image uses Width x Height and norm
// uses [0, NormalizedExtent) on both axes.
type ConsoleStep struct {
	Action     string   `json:"action"`
	X          int      `json:"x,omitempty"`
	Y          int      `json:"y,omitempty"`
	ToX        int      `json:"to_x,omitempty"`
	ToY        int      `json:"to_y,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
	CoordSpace string   `json:"coord_space,omitempty"`
	Button     string   `json:"button,omitempty"`
	Key        string   `json:"key,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"`
	Delta      int      `json:"delta,omitempty"`
	Horizontal bool     `json:"horizontal,omitempty"`
	DurationMS int      `json:"duration_ms,omitempty"`
	Region     *Region  `json:"region,omitempty"`
	MaxEdge    *int     `json:"max_edge,omitempty"`
	Format     string   `json:"format,omitempty"`
}

type ConsoleBatchResult struct {
	OperationID  string             `json:"operation_id"`
	Executed     int                `json:"executed"`
	Frames       []ScreenshotResult `json:"frames,omitempty"`
	ReleaseState string             `json:"release_state"`
	// Error indicates interruption, even when Executed covers the full plan.
	Error string `json:"error,omitempty"`
}
