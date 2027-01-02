package tools

import "dotway.dev/agent/internal/computer"

// The words of the dialogs of GNOME stay English: Ubuntu 24.04 has no
// Vietnamese translation of them.

func said(vietnamese bool, vi, en string) string {
	if vietnamese {
		return vi
	}
	return en
}

func permissionCard(kind permissionKind, both, vietnamese bool) computer.BadgePrompt {
	say := func(vi, en string) string { return said(vietnamese, vi, en) }
	allow := computer.PromptOption{ID: "allow", Label: say("Cấp quyền", "Allow"), Icon: "shield-check"}
	later := computer.PromptOption{ID: "later", Label: say("Để sau", "Not now"), Icon: "clock"}
	if both {
		allow.Label = say("Xem và điều khiển", "See and control")
		return computer.BadgePrompt{Question: say("Cho phép AI xem và điều khiển?", "Let AI see and control this screen?"), Icon: "device-desktop",
			Options: []computer.PromptOption{allow, {ID: "view", Label: say("Chỉ xem màn hình", "See the screen only"), Icon: "device-desktop"}, later}}.WithNote(say(
			"GNOME mở một hộp Remote Desktop cho cả hai. Bạn chọn màn hình, bật “Allow Remote Interaction”, giữ dấu “Remember This Selection” rồi bấm Share. Bấm Stop là thu hồi.",
			"GNOME opens one Remote Desktop dialog for both. Choose the display, turn “Allow Remote Interaction” on, keep “Remember This Selection” ticked and press Share. Stop takes it back."))
	}
	switch kind {
	case permitWindow:
		return computer.BadgePrompt{Question: say("Cho phép AI xem một cửa sổ?", "Let AI see one window?"), Icon: "device-desktop",
			Options: []computer.PromptOption{allow, later}}.WithNote(say(
			"GNOME sẽ mở hộp Share Screen. Bạn chọn đúng cửa sổ trong danh sách, giữ dấu “Remember this selection” rồi bấm Share. AI không thấy phần khác của màn hình.",
			"GNOME opens Share Screen. Choose the window in its list, keep “Remember this selection” ticked and press Share. AI sees nothing else."))
	case permitInput:
		allow.Label, allow.Icon = say("Chuột và bàn phím", "Mouse and keyboard"), "shield-check"
		return computer.BadgePrompt{Question: say("Cho phép AI điều khiển màn hình này?", "Let AI control this screen?"), Icon: "device-desktop",
			Options: []computer.PromptOption{allow, {ID: "mouse", Label: say("Chỉ chuột", "Mouse only"), Icon: "circle-check"}, later}}.WithNote(say(
			"GNOME sẽ mở hộp Remote Desktop. Bạn chọn màn hình, bật “Allow Remote Interaction”, giữ dấu “Remember This Selection” rồi bấm Share. Bấm Stop là thu hồi.",
			"GNOME opens Remote Desktop. Choose the display, turn “Allow Remote Interaction” on, keep “Remember This Selection” ticked and press Share. Stop takes it back."))
	}
	return computer.BadgePrompt{Question: say("Cho phép AI xem màn hình?", "Let AI see this screen?"), Icon: "device-desktop",
		Options: []computer.PromptOption{allow, later}}.WithNote(say(
		"GNOME sẽ mở hộp Share Screen. Bạn chọn màn hình, giữ dấu “Remember this selection” rồi bấm Share. Quyền được nhớ tới khi bạn thu hồi.",
		"GNOME opens Share Screen. Choose the display, keep “Remember this selection” ticked and press Share. It lasts until you take it back."))
}

// permissionSwitchCard follows a dialog in which the person pressed Share and
// left the switch for the input off, or chose no display. shared: the display is
// shared, so pictures can be all that they want. again: the dialog may open again.
func permissionSwitchCard(display, shared, again, vietnamese bool) computer.BadgePrompt {
	say := func(vi, en string) string { return said(vietnamese, vi, en) }
	open := computer.PromptOption{ID: "allow", Label: say("Mở lại hộp GNOME", "Open the dialog again"), Icon: "shield-check"}
	later := computer.PromptOption{ID: "later", Label: say("Để sau", "Not now"), Icon: "clock"}
	if display {
		return computer.BadgePrompt{Question: say("Chưa chọn màn hình nào", "No display was chosen"), Icon: "alert-triangle", Options: []computer.PromptOption{open, later}}.WithNote(say(
			"Bạn đã bấm Share nhưng chưa chọn màn hình. Mở lại hộp, bấm vào màn hình trong danh sách, bật “Allow Remote Interaction” rồi bấm Share. AI chưa có quyền gì.",
			"You pressed Share without a display. Open the dialog again, click the display in its list, turn “Allow Remote Interaction” on, then press Share. AI has no permission yet."))
	}
	if shared {
		options := []computer.PromptOption{open, {ID: "view", Label: say("Chỉ cho xem", "See the screen only"), Icon: "device-desktop"}, later}
		if !again {
			options = options[1:]
		}
		return computer.BadgePrompt{Question: say("Chưa bật điều khiển", "Control is still off"), Icon: "alert-triangle", Options: options}.WithNote(say(
			"Bạn đã chia sẻ màn hình, nhưng “Allow Remote Interaction” còn tắt, vì GNOME luôn để tắt sẵn. Muốn AI bấm và gõ thì mở lại hộp, bật công tắc rồi bấm Share.",
			"You shared the display, but “Allow Remote Interaction” is off: GNOME always starts with it off. To let AI click and type, open the dialog again, turn it on, then press Share."))
	}
	return computer.BadgePrompt{Question: say("Chưa bật “Allow Remote Interaction”", "“Allow Remote Interaction” is off"), Icon: "alert-triangle",
		Options: []computer.PromptOption{open, later}}.WithNote(say(
		"Bạn đã bấm Share nhưng công tắc này còn tắt, vì GNOME luôn để tắt sẵn. Mở lại hộp, gạt công tắc sang bật rồi bấm Share. AI chưa điều khiển được gì.",
		"You pressed Share, but GNOME always starts with this switch off. Open the dialog again, turn the switch on, then press Share. AI cannot control anything yet."))
}

func permissionWaiting(kind permissionKind, devices computer.InputDevices, vietnamese bool) computer.BadgePrompt {
	say := func(vi, en string) string { return said(vietnamese, vi, en) }
	note := say("Trong hộp Share Screen: chọn màn hình, giữ dấu “Remember this selection”, bấm Share. Dotway chưa có quyền cho tới lúc đó.",
		"In Share Screen: choose the display, keep “Remember this selection” ticked, press Share. Until then Dotway has no permission.")
	switch {
	case kind == permitWindow:
		note = say("Trong hộp Share Screen: chọn cửa sổ trong danh sách, giữ dấu “Remember this selection”, bấm Share. Dotway chưa có quyền cho tới lúc đó.",
			"In Share Screen: choose the window in the list, keep “Remember this selection” ticked, press Share. Until then Dotway has no permission.")
	case kind == permitInput && devices.Has(computer.InputKeyboard):
		note = say("Trong hộp Remote Desktop: chọn màn hình, bật “Allow Remote Interaction”, bấm Share. Giữ “Allow Clipboard Access” để AI gõ được chữ có dấu.",
			"In Remote Desktop: choose the display, turn “Allow Remote Interaction” on, press Share. Keep “Allow Clipboard Access” on for letters that your keyboard does not have.")
	case kind == permitInput:
		note = say("Trong hộp Remote Desktop: chọn màn hình, bật “Allow Remote Interaction”, bấm Share. Bạn chỉ cho phép chuột.",
			"In Remote Desktop: choose the display, turn “Allow Remote Interaction” on, press Share. You allow the mouse only.")
	}
	return computer.LocalNotice(say("Đang chờ bạn bấm Share", "Waiting for you to press Share"), "clock", note)
}

func permissionResult(kind permissionKind, both bool, devices computer.InputDevices, state permissionState, remembered, vietnamese bool) computer.BadgePrompt {
	say := func(vi, en string) string { return said(vietnamese, vi, en) }
	input := kind == permitInput
	pick := func(yes bool, a, b string) string {
		if yes {
			return a
		}
		return b
	}
	switch state {
	case permissionGranted:
		what := say("AI đã được xem màn hình", "AI can see this screen")
		if kind == permitWindow {
			what = say("AI đã được xem cửa sổ", "AI can see this window")
		} else if input && both {
			what = say("AI được xem và điều khiển", "AI can see and control")
		} else if input {
			what = pick(devices.Has(computer.InputKeyboard), say("AI được dùng chuột và phím", "AI can use mouse and keys"), say("AI được dùng chuột", "AI can use the mouse"))
		}
		if !remembered {
			return computer.LocalNotice(pick(input, say("Được phép cho một lần", "Allowed for one time"), say("Được phép cho một lần xem", "Allowed for one look")), "shield-check",
				say("GNOME không nhớ lựa chọn này. Lần sau sẽ hỏi lại.", "GNOME does not remember your choice. The next time asks again."))
		}
		return computer.LocalNotice(what, "shield-check", say("GNOME đã nhớ lựa chọn. Thu hồi bằng nút Stop, hoặc trong Dotway ở mục Quyền.",
			"GNOME remembers your choice. Take it back with Stop, or in Dotway under Permissions."))
	case permissionDeclined:
		return computer.LocalNotice(pick(input, pick(both, say("Chưa có quyền xem, điều khiển", "No permission to see or control"), say("Chưa có quyền điều khiển", "No permission to control")), say("Chưa có quyền xem", "No permission for the screen")), "circle-x",
			pick(input && !both, say("AI không bấm chuột hay gõ phím được. Trong hộp của GNOME cần bật “Allow Remote Interaction”.", "AI cannot click or type. The dialog of GNOME needs “Allow Remote Interaction” turned on."),
				pick(both, say("Bạn đã không cho phép. AI không xem và không điều khiển được. Cấp lại trong Dotway, mục Quyền.", "You did not allow it. AI cannot see or control this screen. You can still allow it in Dotway under Permissions."),
					say("Bạn đã không cho phép. AI không xem được.", "You did not allow it. AI cannot see it."))))
	case permissionExpired:
		return computer.LocalNotice(say("Hết thời gian chờ", "The time is over"), "clock",
			say("Chưa có quyền nào được cấp. AI có thể hỏi lại khi cần.", "Nothing was allowed. AI can ask again when it needs to."))
	}
	return computer.LocalNotice(say("GNOME chưa cấp quyền", "GNOME gave no permission"), "alert-triangle",
		say("Hộp của GNOME không trả về quyền nào. AI có thể hỏi lại.", "The dialog of GNOME returned no permission. AI can ask again."))
}
