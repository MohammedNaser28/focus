import Quickshell
import QtQuick

ShellRoot {
    id: root

    Variants {
        model: Quickshell.screens

        delegate: Overlay {
            required property ShellScreen modelData
            targetScreen: modelData
        }
    }
}
