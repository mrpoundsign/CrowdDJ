package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
)

// SimulatorTabView provides a test console to simulate chat commands in-app.
type SimulatorTabView struct {
	sim        *platform.Simulator
	userEntry  *widget.Entry
	roleSelect *widget.Select
	msgEntry   *widget.Entry
	sendBtn    *widget.Button
	logView    *widget.Entry
	logBuffer  strings.Builder
	onRefresh  func()
}

// NewSimulatorTabView creates a simulator tab view.
func NewSimulatorTabView(sim *platform.Simulator, onRefresh func()) *SimulatorTabView {
	return &SimulatorTabView{
		sim:       sim,
		onRefresh: onRefresh,
	}
}

// Build creates the Fyne canvas object for the Simulator.
func (v *SimulatorTabView) Build() fyne.CanvasObject {
	v.userEntry = widget.NewEntry()
	v.userEntry.SetText("TestViewer")

	v.roleSelect = widget.NewSelect([]string{
		config.UserLevelEveryone,
		config.UserLevelSubscriber,
		config.UserLevelVIP,
		config.UserLevelModerator,
		config.UserLevelBroadcaster,
	}, nil)
	v.roleSelect.SetSelected(config.UserLevelEveryone)

	v.msgEntry = widget.NewEntry()
	v.msgEntry.SetPlaceHolder("Type command (e.g. !sr Queen Bohemian Rhapsody, !song, !voteskip, !skip)...")

	v.sendBtn = widget.NewButtonWithIcon("Send Test Message", theme.MailSendIcon(), func() {
		v.handleSend()
	})
	v.sendBtn.Importance = widget.HighImportance

	v.msgEntry.OnSubmitted = func(_ string) {
		v.handleSend()
	}

	headerForm := widget.NewForm(
		widget.NewFormItem("Username:", v.userEntry),
		widget.NewFormItem("Role:", v.roleSelect),
		widget.NewFormItem("Message / Command:", v.msgEntry),
	)

	quickBtns := container.NewHBox(
		widget.NewButton("!sr Queen", func() { v.msgEntry.SetText("!sr Queen Bohemian Rhapsody"); v.handleSend() }),
		widget.NewButton("!sr Rick Astley", func() { v.msgEntry.SetText("!sr Never Gonna Give You Up"); v.handleSend() }),
		widget.NewButton("!song", func() { v.msgEntry.SetText("!song"); v.handleSend() }),
		widget.NewButton("!next", func() { v.msgEntry.SetText("!next"); v.handleSend() }),
		widget.NewButton("!voteskip", func() { v.msgEntry.SetText("!voteskip"); v.handleSend() }),
		widget.NewButton("!wrongsong", func() { v.msgEntry.SetText("!wrongsong"); v.handleSend() }),
	)

	v.logView = widget.NewMultiLineEntry()
	v.logView.Wrapping = fyne.TextWrapWord
	v.logView.Disable()
	v.logAppend("--- Chat Simulator Ready. Type stream commands to test zero-auth song requests without a live stream. ---")

	topBox := container.NewVBox(
		widget.NewLabelWithStyle("Interactive Chat Simulator", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		headerForm,
		container.NewHBox(v.sendBtn),
		widget.NewLabel("Quick Command Shortcuts:"),
		quickBtns,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Chat & Bot Activity Log", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
	)

	return container.NewBorder(topBox, nil, nil, nil, v.logView)
}

func (v *SimulatorTabView) handleSend() {
	user := strings.TrimSpace(v.userEntry.Text)
	if user == "" {
		user = "TestViewer"
	}
	role := v.roleSelect.Selected
	text := strings.TrimSpace(v.msgEntry.Text)
	if text == "" {
		return
	}

	v.logAppend(fmt.Sprintf("[%s] @%s: %s", role, user, text))
	v.msgEntry.SetText("")

	res := v.sim.Send(user, role, text)
	if res.Handled {
		if res.Reply != "" {
			v.logAppend(fmt.Sprintf("  🤖 [Bot Reply]: %s", res.Reply))
		}
		if res.Action != "" {
			v.logAppend(fmt.Sprintf("  ⚡ [Triggered Action]: %s", res.Action))
		}
	} else {
		v.logAppend("  (Not a recognized media request command)")
	}

	if v.onRefresh != nil {
		v.onRefresh()
	}
}

func (v *SimulatorTabView) logAppend(line string) {
	v.logBuffer.WriteString(line + "\n")
	if v.logView != nil {
		v.logView.SetText(v.logBuffer.String())
	}
}
