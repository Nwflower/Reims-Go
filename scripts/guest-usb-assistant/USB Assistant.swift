// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

@main
struct USBAssistant: App {
    var body: some Scene {
        Window("USB Assistant", id: "usb-assistant") {
            AssistantWindow()
        }
        .defaultSize(width: 640, height: 460)
    }
}

@MainActor
private final class AssistantModel: ObservableObject {
    @Published private(set) var usb = USBStatus.loading
    @Published private(set) var tools: GuestToolsStatus?
    @Published private(set) var refreshing = false

    func refresh() async {
        guard !refreshing else { return }
        refreshing = true
        let (usb, tools) = await Task.detached(priority: .utility) {
            (GuestProbe.usb(), GuestProbe.tools())
        }.value
        self.usb = usb
        self.tools = tools
        refreshing = false
    }
}

@MainActor
private struct AssistantWindow: View {
    @StateObject private var model = AssistantModel()
    @State private var installerFailed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            VStack(alignment: .leading, spacing: 9) {
                Text("Apple mobile devices")
                    .font(.system(size: 24, weight: .semibold))
                    .accessibilityAddTraits(.isHeader)
                deviceContent
            }
            .frame(maxHeight: .infinity)

            toolsSection
        }
        .padding(22)
        .frame(minWidth: 500, minHeight: 360)
        .background(Color(nsColor: .windowBackgroundColor))
        .toolbar {
            ToolbarItem {
                Button {
                    Task { await model.refresh() }
                } label: {
                    Label("Refresh", systemImage: "arrow.clockwise")
                }
                .disabled(model.refreshing)
                .keyboardShortcut("r", modifiers: .command)
                .help("Refresh device status")
            }
        }
        .task {
            while !Task.isCancelled {
                await model.refresh()
                try? await Task.sleep(for: .seconds(3))
            }
        }
        .alert("Could not open the Guest Tools installer", isPresented: $installerFailed) {
            Button("OK", role: .cancel) {}
        } message: {
            Text("Open Install-Reims-Tools.command on REIMSTOOLS in Finder.")
        }
    }

    @ViewBuilder
    private var deviceContent: some View {
        switch model.usb {
        case .loading:
            VStack(spacing: 10) {
                ProgressView()
                    .controlSize(.small)
                Text("Checking USB devices…")
                    .foregroundStyle(.secondary)
            }
            .panel()
        case .unavailable:
            deviceMessage("USB status unavailable", detail: "Refresh to try again.", icon: "exclamationmark.circle")
        case .available(let devices) where devices.isEmpty:
            deviceMessage(
                "No Apple mobile devices connected",
                detail: "Connect a device to this virtual machine from the Windows host.",
                icon: "cable.connector"
            )
        case .available(let devices):
            ScrollView {
                VStack(spacing: 0) {
                    ForEach(devices) { device in
                        deviceRow(device)
                        if device.id != devices.last?.id {
                            Divider().padding(.leading, 70)
                        }
                    }
                }
            }
            .panel()
        }
    }

    private func deviceMessage(_ title: LocalizedStringKey, detail: LocalizedStringKey, icon: String) -> some View {
        VStack(spacing: 10) {
            Image(systemName: icon)
                .font(.system(size: 29, weight: .medium))
                .foregroundStyle(Color.accentColor)
                .padding(14)
                .background(Color.accentColor.opacity(0.11), in: RoundedRectangle(cornerRadius: 16))
                .accessibilityHidden(true)
            Text(title)
                .font(.headline)
            Text(detail)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
        }
        .padding(22)
        .panel()
    }

    private func deviceRow(_ device: USBDevice) -> some View {
        HStack(spacing: 13) {
            Image(systemName: device.kind.icon)
                .font(.system(size: 21))
                .foregroundStyle(Color.accentColor)
                .frame(width: 41, height: 41)
                .background(Color.accentColor.opacity(0.11), in: RoundedRectangle(cornerRadius: 10))
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 4) {
                Text(String(localized: device.kind.title))
                    .font(.headline)
                Text("USB ID 05AC:\(device.product)")
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
            }
            Spacer()
            if let location = device.location {
                Text("USB location \(location)")
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
            }
        }
        .padding(13)
        .accessibilityElement(children: .combine)
    }

    private var toolsSection: some View {
        HStack(spacing: 12) {
            Image(systemName: "shippingbox")
                .font(.system(size: 19, weight: .medium))
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text("Guest Tools")
                    .font(.headline)
                    .accessibilityAddTraits(.isHeader)
                if let tools = model.tools {
                    Text(String(localized: tools.title))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer()
            if model.tools?.installerAvailable == true {
                Button("Open Installer") {
                    installerFailed = !NSWorkspace.shared.open(GuestToolsStatus.installer)
                }
            } else if model.tools != nil && model.tools?.loaded != true {
                Text("Mount REIMSTOOLS in Reims-Go to install or repair.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.trailing)
                    .frame(maxWidth: 220, alignment: .trailing)
            }
        }
        .padding(14)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12))
        .overlay {
            RoundedRectangle(cornerRadius: 12)
                .strokeBorder(Color(nsColor: .separatorColor), lineWidth: 1)
        }
    }
}

private extension View {
    func panel() -> some View {
        frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12))
            .overlay {
                RoundedRectangle(cornerRadius: 12)
                    .strokeBorder(Color(nsColor: .separatorColor), lineWidth: 1)
            }
    }
}
