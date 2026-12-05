// SPDX-License-Identifier: Apache-2.0

import Darwin
import Foundation

struct USBDevice: Identifiable, Sendable {
    enum Kind: String, Sendable {
        case iphone, ipad, ipod, mobile, recovery, dfu

        var title: LocalizedStringResource {
            switch self {
            case .iphone: "iPhone"
            case .ipad: "iPad"
            case .ipod: "iPod"
            case .mobile: "Apple mobile device"
            case .recovery: "Recovery mode"
            case .dfu: "DFU mode"
            }
        }

        var icon: String {
            switch self {
            case .iphone, .ipod: "iphone"
            case .ipad: "ipad"
            case .mobile: "cable.connector"
            case .recovery, .dfu: "exclamationmark.arrow.triangle.2.circlepath"
            }
        }
    }

    let id: String
    let kind: Kind
    let product: String
    let location: String?

    static func parse(_ text: String) throws -> [USBDevice] {
        try text.split(separator: "\n").enumerated().map { offset, line in
            let fields = line.split(separator: "\t")
            guard fields.count == 3, let kind = Kind(rawValue: String(fields[0])),
                  fields[1].count == 4, UInt16(fields[1], radix: 16) != nil else {
                throw ProbeError.unexpectedOutput
            }
            let product = String(fields[1])
            let location = fields[2] == "-" ? nil : String(fields[2]).uppercased()
            return USBDevice(id: "\(product)-\(location ?? "unknown")-\(offset)",
                             kind: kind, product: product, location: location)
        }
    }
}

enum USBStatus: Sendable {
    case loading, available([USBDevice]), unavailable
}

struct GuestToolsStatus: Sendable {
    static let installer = URL(fileURLWithPath: "/Volumes/REIMSTOOLS/Install-Reims-Tools.command")

    let configured: Bool
    let loaded: Bool
    let installerAvailable: Bool

    var title: LocalizedStringResource {
        if !configured { return "Not installed" }
        return loaded ? "Loaded" : "Not loaded"
    }
}

enum ProbeError: Error {
    case unexpectedOutput
}

enum GuestProbe {
    static func usb() -> USBStatus {
        guard let script = Bundle.main.url(forResource: "usb-devices", withExtension: "sh") else {
            return .unavailable
        }
        let process = Process()
        let output = Pipe()
        process.executableURL = URL(fileURLWithPath: "/bin/sh")
        process.arguments = [script.path]
        process.standardOutput = output
        process.standardError = FileHandle.nullDevice
        do {
            try process.run()
            let data = output.fileHandleForReading.readDataToEndOfFile()
            process.waitUntilExit()
            guard process.terminationStatus == 0, let text = String(data: data, encoding: .utf8) else {
                return .unavailable
            }
            return .available(try USBDevice.parse(text))
        } catch {
            return .unavailable
        }
    }

    static func tools() -> GuestToolsStatus {
        let files = FileManager.default
        let home = files.homeDirectoryForCurrentUser
        let configuration = home.appendingPathComponent("Library/Application Support/ReimsGuestTools/config")
        let agent = home.appendingPathComponent("Library/LaunchAgents/com.reimsgo.guest-tools.plist")
        let configured = files.fileExists(atPath: configuration.path) && files.fileExists(atPath: agent.path)
        return GuestToolsStatus(
            configured: configured,
            loaded: configured && agentLoaded(),
            installerAvailable: files.isExecutableFile(atPath: GuestToolsStatus.installer.path)
        )
    }

    private static func agentLoaded() -> Bool {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        process.arguments = ["print", "gui/\(getuid())/com.reimsgo.guest-tools"]
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        do {
            try process.run()
            process.waitUntilExit()
            return process.terminationStatus == 0
        } catch {
            return false
        }
    }
}
