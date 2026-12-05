import Quickshell
import Quickshell.Io
import Quickshell.Wayland
import QtQuick
import QtQuick.Layouts
import "Theme.js" as Theme

PanelWindow {
    id: win
    required property ShellScreen targetScreen

    screen: targetScreen
    visible: shown
    anchors {
        top: true
        bottom: true
        left: true
        right: true
    }
    color: "transparent"
    exclusionMode: ExclusionMode.Ignore
    WlrLayershell.layer: WlrLayer.Overlay
    WlrLayershell.keyboardFocus: shown ? WlrKeyboardFocus.Exclusive : WlrKeyboardFocus.None
    WlrLayershell.namespace: "focusd-overlay"

    property var currentState: null
    property bool shown: currentState !== null
    property string instanceId: currentState ? (currentState.instance_id || "") : ""
    property string mode: currentState ? (currentState.mode || "not_working") : "not_working"
    property double receivedAt: 0
    property int baseLost: 0
    property int baseWork: 0
    property int baseFajr: 0

    property real k: Theme.scaleFor(height)
    property int tTitle: Math.round(52 * k)
    property int tClock: Math.round(72 * k)
    property int tBody: Math.round(24 * k)
    property int tSmall: Math.round(18 * k)
    property int tButton: Math.round(20 * k)
    property int tick: 0
    property bool everConnected: false
    property bool breakMenuOpen: false

    function nowSeconds() { return Date.now() / 1000.0; }
    function elapsed() { tick; return receivedAt > 0 ? Math.max(0, nowSeconds() - receivedAt) : 0; }
    function lostDisplay() { return baseLost + Math.floor(elapsed()); }
    function workDisplay() { return baseWork + Math.floor(elapsed()); }
    function fajrDisplay() { return Math.max(0, baseFajr - Math.floor(elapsed())); }

    function applyState(msg) {
        currentState = msg;
        receivedAt = nowSeconds();
        baseLost = msg.lost_seconds || 0;
        baseWork = msg.work_seconds || 0;
        baseFajr = msg.fajr_remaining_seconds || 0;
        escHeld = 0;
        escTimer.stop();
        hotspotHeld = 0;
        hotspotTimer.stop();
        breakMenuOpen = false;
    }

    function clearState() {
        currentState = null;
        escTimer.stop();
        hotspotTimer.stop();
        escHeld = 0;
        hotspotHeld = 0;
        breakMenuOpen = false;
    }

    function send(obj) {
        obj.v = 1;
        obj.instance_id = instanceId;
        obj.screen = targetScreen.name || "";
        sock.write(JSON.stringify(obj) + "\n");
        sock.flush();
    }

    function sendAnswer(action, breakMinutes, taskId) {
        if (!shown) return;
        var msg = { type: "answer", action: action };
        if (breakMinutes !== undefined && breakMinutes > 0) msg.break_minutes = breakMinutes;
        if (taskId !== undefined && taskId !== "") msg.task_id = taskId;
        send(msg);
    }

    function requestEscape() {
        if (!shown) return;
        send({ type: "escape" });
        clearState();
    }

    property real escHeld: 0
    property real hotspotHeld: 0

    Timer {
        id: escTimer
        interval: 100
        repeat: true
        running: false
        onTriggered: {
            escHeld += interval;
            if (escHeld >= Theme.holdMs) {
                escTimer.stop();
                win.requestEscape();
            }
        }
    }

    Timer {
        id: hotspotTimer
        interval: 100
        repeat: true
        running: false
        onTriggered: {
            hotspotHeld += interval;
            if (hotspotHeld >= Theme.holdMs) {
                hotspotTimer.stop();
                win.requestEscape();
            }
        }
    }

    Timer {
        interval: 1000
        running: shown
        repeat: true
        onTriggered: win.tick += 1
    }

    Socket {
        id: sock
        path: {
            var p = Quickshell.env("FOCUSD_SOCK");
            if (p && p.length > 0) return String(p);
            var rt = Quickshell.env("XDG_RUNTIME_DIR");
            rt = (rt && String(rt).length > 0) ? String(rt) : "/tmp";
            return rt + "/focusd.sock";
        }
        connected: true

        parser: SplitParser {
            splitMarker: "\n"
            onRead: msg => {
                if (!msg || msg.length === 0) return;
                var obj;
                try { obj = JSON.parse(msg); } catch (e) { console.log("bad json", msg); return; }
                if (obj.v !== 1) return;
                if (obj.type === "state") {
                    win.applyState(obj);
                } else if (obj.type === "dismiss") {
                    if (obj.instance_id === win.instanceId) win.clearState();
                }
            }
        }

        onError: err => {
            console.log("socket error", err);
        }
        onConnectionStateChanged: {
            if (connected) {
                win.everConnected = true;
            } else if (win.everConnected) {
                console.log("socket disconnected, quitting");
                Qt.quit();
            }
        }
    }

    // Backdrop - PanelWindow.color does not paint reliably in 0.3.1
    Rectangle {
        anchors.fill: parent
        color: Theme.bg
        visible: win.shown

        FocusScope {
            anchors.fill: parent
            focus: win.shown

            Keys.onPressed: event => {
                if (event.key === Qt.Key_Escape) {
                    if (!event.isAutoRepeat && !escTimer.running) {
                        escHeld = 0;
                        escTimer.start();
                    }
                    event.accepted = true;
                }
            }
            Keys.onReleased: event => {
                if (event.key === Qt.Key_Escape) {
                    if (!event.isAutoRepeat) {
                        escTimer.stop();
                        escHeld = 0;
                    }
                    event.accepted = true;
                }
            }

            ColumnLayout {
                anchors.fill: parent
                anchors.margins: Math.round(48 * k)
                spacing: 0

                Item { Layout.fillHeight: true; Layout.fillWidth: true }

                ColumnLayout {
                    Layout.alignment: Qt.AlignHCenter
                    Layout.fillWidth: true
                    spacing: Math.round(Theme.gap * k)

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        text: win.mode === "working" ? "Still working?" : "Where did the time go?"
                        color: Theme.text
                        font.pixelSize: tTitle
                        font.family: Theme.monoFont
                        font.weight: Font.Medium
                    }

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        visible: win.mode !== "working"
                        text: "Lost time"
                        color: Theme.dim
                        font.pixelSize: tSmall
                        font.family: Theme.monoFont
                    }

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        text: Theme.fmtClock(win.mode === "working" ? win.workDisplay() : win.lostDisplay())
                        color: Theme.accent
                        font.pixelSize: tClock
                        font.family: Theme.monoFont
                        font.weight: Font.DemiBold
                    }

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        visible: win.mode === "working"
                        text: "work this session"
                        color: Theme.dim
                        font.pixelSize: tSmall
                        font.family: Theme.monoFont
                    }

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(24 * k)
                        visible: win.mode !== "working"

                        ColumnLayout {
                            spacing: Math.round(4 * k)
                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                text: "Time to Fajr"
                                color: Theme.dim
                                font.pixelSize: tSmall
                                font.family: Theme.monoFont
                            }
                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                text: Theme.fmtClock(win.fajrDisplay())
                                color: Theme.text
                                font.pixelSize: Math.round(34 * k)
                                font.family: Theme.monoFont
                            }
                        }

                        Rectangle {
                            width: 1
                            Layout.preferredHeight: Math.round(48 * k)
                            color: Theme.sageDim
                        }

                        ColumnLayout {
                            spacing: Math.round(4 * k)
                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                text: "Not yet"
                                color: Theme.dim
                                font.pixelSize: tSmall
                                font.family: Theme.monoFont
                            }
                            Text {
                                Layout.alignment: Qt.AlignHCenter
                                text: (win.currentState ? win.currentState.refusals : 0) + "/" + (win.currentState ? win.currentState.refusals_limit : 0)
                                color: Theme.text
                                font.pixelSize: Math.round(34 * k)
                                font.family: Theme.monoFont
                            }
                        }
                    }

                    Text {
                        Layout.alignment: Qt.AlignHCenter
                        Layout.maximumWidth: Math.min(parent.width, Math.round(900 * k))
                        visible: win.mode !== "working" && win.currentState && win.currentState.advice && win.currentState.advice.length > 0
                        text: win.currentState ? (win.currentState.advice || "") : ""
                        color: Theme.text
                        font.pixelSize: tBody
                        font.family: Theme.arabicFont
                        wrapMode: Text.WordWrap
                        horizontalAlignment: Text.AlignHCenter
                        LayoutMirroring.enabled: true
                        textFormat: Text.PlainText
                    }

                    Rectangle {
                        Layout.alignment: Qt.AlignHCenter
                        Layout.preferredWidth: Math.min(parent ? parent.width : 900, Math.round(920 * k))
                        Layout.preferredHeight: taskCol.implicitHeight + Math.round(28 * k)
                        radius: Math.round(Theme.radius * k)
                        color: "transparent"
                        border.color: Theme.sageDim
                        border.width: 1
                        visible: win.currentState && (win.currentState.active_task || win.currentState.task_pick_mode)

                        ColumnLayout {
                            id: taskCol
                            anchors.fill: parent
                            anchors.margins: Math.round(16 * k)
                            spacing: Math.round(8 * k)

                            Text {
                                text: win.currentState && win.currentState.task_pick_mode ? "PICK A TASK" : "ACTIVE TASK"
                                color: Theme.dim
                                font.pixelSize: Math.round(12 * k)
                                font.family: Theme.monoFont
                            }

                            Text {
                                visible: !!(win.currentState && win.currentState.active_task && !win.currentState.task_pick_mode)
                                text: {
                                    var t = win.currentState && win.currentState.active_task ? win.currentState.active_task : null;
                                    if (!t) return "";
                                    var parts = [];
                                    if (t.project_name) parts.push(t.project_name);
                                    if (t.section_name) parts.push(t.section_name);
                                    var prefix = parts.length > 0 ? ("[" + parts.join(" / ") + "] ") : "";
                                    return prefix + (t.content || "");
                                }
                                color: Theme.text
                                font.pixelSize: Math.round(24 * k)
                                font.family: Theme.monoFont
                                wrapMode: Text.WordWrap
                                Layout.fillWidth: true
                            }

                            Text {
                                visible: !!(win.currentState && win.currentState.active_task && !win.currentState.task_pick_mode && win.currentState.active_task.due)
                                text: {
                                    var t = win.currentState && win.currentState.active_task ? win.currentState.active_task : null;
                                    return t && t.due ? ("due: " + t.due) : "";
                                }
                                color: Theme.accent
                                font.pixelSize: Math.round(14 * k)
                                font.family: Theme.monoFont
                            }

                            Text {
                                visible: !!(win.currentState && win.currentState.task_sync_error && win.currentState.task_sync_error.length > 0)
                                text: win.currentState ? ("sync: " + (win.currentState.task_sync_error || "")) : ""
                                color: Theme.danger
                                font.pixelSize: Math.round(13 * k)
                                font.family: Theme.monoFont
                                wrapMode: Text.WordWrap
                                Layout.fillWidth: true
                            }

                            ColumnLayout {
                                Layout.fillWidth: true
                                spacing: Math.round(8 * k)
                                visible: !!(win.currentState && win.currentState.task_pick_mode)

                                Text {
                                    visible: !!(win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0)
                                    text: {
                                        var t = (win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0) ? win.currentState.task_candidates[0] : null;
                                        if (!t) return "";
                                        if (t.breadcrumb && t.breadcrumb.length > 0) return t.breadcrumb;
                                        var parts = [];
                                        if (t.project_name) parts.push(t.project_name);
                                        if (t.section_name) parts.push(t.section_name);
                                        var prefix = parts.length > 0 ? ("[" + parts.join(" / ") + "] ") : "";
                                        return prefix + (t.content || "");
                                    }
                                    color: Theme.text
                                    font.pixelSize: Math.round(20 * k)
                                    font.family: Theme.monoFont
                                    wrapMode: Text.WordWrap
                                    Layout.fillWidth: true
                                }

                                Text {
                                    visible: !!(win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0)
                                    text: {
                                        var t = (win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0) ? win.currentState.task_candidates[0] : null;
                                        if (!t) return "";
                                        var bits = [];
                                        if (t.progress_hint) bits.push(t.progress_hint);
                                        if (t.due) bits.push("due: " + t.due);
                                        var total = win.currentState.task_pick_total || 0;
                                        var idx = (win.currentState.task_pick_index || 0) + 1;
                                        if (total > 0) bits.push("group " + idx + " / " + total);
                                        return bits.join("   ");
                                    }
                                    color: Theme.accent
                                    font.pixelSize: Math.round(14 * k)
                                    font.family: Theme.monoFont
                                }

                                Text {
                                    visible: !(win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0)
                                    text: "No tasks found. Run: focusctl task sync"
                                    color: Theme.dim
                                    font.pixelSize: Math.round(14 * k)
                                    font.family: Theme.monoFont
                                }
                            }
                        }
                    }
                }

                Item { Layout.fillHeight: true; Layout.fillWidth: true }

                ColumnLayout {
                    Layout.alignment: Qt.AlignHCenter
                    spacing: Math.round(14 * k)

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(12 * k)
                        visible: win.mode !== "working" && !(win.currentState && win.currentState.task_pick_mode)

                        ActionButton {
                            label: "Start now"
                            accent: true
                            k: win.k
                            visible: !(win.currentState && win.currentState.todoist_enabled && !win.currentState.active_task)
                            onClicked: win.sendAnswer("start")
                        }

                        ActionButton {
                            label: "Complete task"
                            visible: win.currentState && win.currentState.active_task && !win.currentState.task_pick_mode
                            k: win.k
                            onClicked: win.sendAnswer("complete_task")
                        }

                        ActionButton {
                            label: "Switch task"
                            visible: win.currentState && win.currentState.todoist_enabled
                            k: win.k
                            onClicked: win.sendAnswer("switch_task")
                        }

                        ActionButton {
                            label: "Not yet"
                            visible: win.currentState ? win.currentState.refusals < win.currentState.refusals_limit : false
                            k: win.k
                            onClicked: win.sendAnswer("not_yet")
                        }

                        ActionButton {
                            label: "Break"
                            visible: win.currentState ? win.currentState.breaks_left > 0 : false
                            k: win.k
                            onClicked: win.breakMenuOpen = !win.breakMenuOpen
                        }
                    }

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(12 * k)
                        visible: win.mode === "working" && !(win.currentState && win.currentState.task_pick_mode)

                        ActionButton {
                            label: "Still working"
                            accent: true
                            k: win.k
                            onClicked: win.sendAnswer("still_working")
                        }

                        ActionButton {
                            label: "Complete task"
                            visible: win.currentState && win.currentState.active_task && !win.currentState.task_pick_mode
                            k: win.k
                            onClicked: win.sendAnswer("complete_task")
                        }

                        ActionButton {
                            label: "Switch task"
                            visible: win.currentState && win.currentState.todoist_enabled
                            k: win.k
                            onClicked: win.sendAnswer("switch_task")
                        }

                        ActionButton {
                            label: "Stopped"
                            k: win.k
                            onClicked: win.sendAnswer("stopped")
                        }

                        ActionButton {
                            label: "Break"
                            visible: win.currentState ? win.currentState.breaks_left > 0 : false
                            k: win.k
                            onClicked: win.breakMenuOpen = !win.breakMenuOpen
                        }
                    }

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(12 * k)
                        visible: !!(win.currentState && win.currentState.task_pick_mode)

                        ActionButton {
                            label: "Prev"
                            k: win.k
                            onClicked: win.sendAnswer("pick_prev")
                        }

                        ActionButton {
                            label: "Select task"
                            accent: true
                            k: win.k
                            visible: !!(win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0)
                            onClicked: {
                                var t = (win.currentState && win.currentState.task_candidates && win.currentState.task_candidates.length > 0) ? win.currentState.task_candidates[0] : null;
                                if (t) win.sendAnswer("select_task", 0, t.id);
                            }
                        }

                        ActionButton {
                            label: "Next"
                            k: win.k
                            onClicked: win.sendAnswer("pick_next")
                        }
                    }

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(12 * k)
                        visible: !!(win.currentState && win.currentState.task_pick_mode)

                        ActionButton {
                            label: "Prev project"
                            small: true
                            k: win.k
                            onClicked: win.sendAnswer("pick_prev_project")
                        }

                        ActionButton {
                            label: "Next project"
                            small: true
                            k: win.k
                            onClicked: win.sendAnswer("pick_next_project")
                        }
                    }

                    RowLayout {
                        Layout.alignment: Qt.AlignHCenter
                        spacing: Math.round(12 * k)
                        visible: win.breakMenuOpen && win.currentState && win.currentState.breaks_left > 0

                        Repeater {
                            model: win.currentState ? (win.currentState.break_minutes || [10, 20, 30]) : []
                            delegate: ActionButton {
                                required property var modelData
                                label: modelData + " min"
                                k: win.k
                                small: true
                                onClicked: {
                                    win.breakMenuOpen = false;
                                    win.sendAnswer("break", modelData);
                                }
                            }
                        }
                    }
                }

                Item { Layout.preferredHeight: Math.round(12 * k); Layout.fillWidth: true }
            }

            // Hidden emergency hotspot: 60x60 bottom-right, hold 5s
            MouseArea {
                id: hotspot
                width: Theme.hotspotSize
                height: Theme.hotspotSize
                anchors.right: parent.right
                anchors.bottom: parent.bottom
                hoverEnabled: true
                acceptedButtons: Qt.LeftButton
                cursorShape: Qt.ArrowCursor // no cursor change
                onPressed: {
                    hotspotHeld = 0;
                    hotspotTimer.start();
                }
                onReleased: {
                    hotspotTimer.stop();
                    hotspotHeld = 0;
                }
                onCanceled: {
                    hotspotTimer.stop();
                    hotspotHeld = 0;
                }
                onExited: {
                    hotspotTimer.stop();
                    hotspotHeld = 0;
                }
            }
        }
    }

    component ActionButton: Rectangle {
        id: btn
        property string label: ""
        property bool accent: false
        property bool small: false
        property real k: 1.0
        signal clicked

        radius: Math.round(Theme.radius * k)
        color: ma.pressed ? Theme.sageDim : (accent ? Theme.accent : "transparent")
        border.color: accent ? Theme.accent : Theme.sageDim
        border.width: 1
        implicitWidth: Math.max(Math.round((small ? 110 : 150) * k), labelText.implicitWidth + Math.round(36 * k))
        implicitHeight: Math.round((small ? 44 : 52) * k)

        Text {
            id: labelText
            anchors.centerIn: parent
            text: btn.label
            color: btn.accent ? Theme.bg : Theme.text
            font.pixelSize: Math.round((btn.small ? 16 : 20) * k)
            font.family: Theme.monoFont
        }

        MouseArea {
            id: ma
            anchors.fill: parent
            hoverEnabled: true
            cursorShape: Qt.PointingHandCursor
            onClicked: btn.clicked()
        }
    }
}
