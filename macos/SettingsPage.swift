import AppKit
import SwiftUI

struct SettingsPage: View {
    @Environment(Store.self) private var store
    @AppStorage("showDockIcon") private var showDockIcon = false
    @State private var launchAtLogin = AppPreference.launchesAtLogin
    @State private var launchError: String?
    @State private var link = CLILink.State()
    @State private var copiedCommand = false

    var body: some View {
        @Bindable var store = store
        Page(title: "Settings") {
            EmptyView()
        } content: {
            VStack(alignment: .leading, spacing: 30) {
                SettingsSection("General") {
                    SettingsRow(symbol: "arrow.clockwise", title: "Refresh every",
                                detail: "aiu reads each account at most once every 5 minutes, shared with the terminal.") {
                        Picker("Refresh every", selection: $store.refreshMinutes) {
                            ForEach([5, 10, 15, 30], id: \.self) { Text("\($0) min").tag($0) }
                        }
                        .labelsHidden()
                        .fixedSize()
                    }
                    SettingsRow(symbol: "power", title: "Launch at login",
                                detail: launchError, detailColor: DashPalette.spent) {
                        Toggle("Launch at login", isOn: AppPreference.launchAtLogin($launchAtLogin, error: $launchError))
                    }
                    SettingsRow(symbol: "dock.rectangle", title: "Show Dock icon",
                                detail: "The menu bar icon stays either way.") {
                        Toggle("Show Dock icon", isOn: $showDockIcon)
                            .onChange(of: showDockIcon) { _, show in AppPreference.showDockIcon(show) }
                    }
                }

                SettingsSection("Command Line") {
                    SettingsRow(symbol: "terminal", title: "Terminal command",
                                detail: terminalDetail, detailColor: link.error == nil ? nil : DashPalette.warn,
                                detailLineLimit: 1) {
                        if link.isInstalled {
                            Button("Remove") { Task { link = await CLILink.run("remove") } }
                        } else if link.canInstall {
                            Button("Install") { Task { link = await CLILink.run("install") } }
                        }
                    }
                }

                SettingsSection("Privacy") {
                    Button {
                        OnboardingWindow.show(store)
                    } label: {
                        SettingsRow(symbol: "key", title: "Keychain access",
                                    detail: store.needsKeychainApproval ? "macOS will ask before AIU can read a login" : "Check which logins macOS would ask about",
                                    detailColor: store.needsKeychainApproval ? .accentColor : nil) {
                            Image(systemName: "chevron.right")
                                .font(.callout.weight(.semibold))
                                .foregroundStyle(.secondary)
                        }
                    }
                    .buttonStyle(.plain)
                }

                SettingsSection("Updates") {
                    SettingsRow(symbol: "arrow.down.circle", title: "Check for updates automatically") {
                        Toggle("Check for updates automatically", isOn: $store.autoCheckUpdates)
                    }
                    SettingsRow(symbol: "shippingbox", title: "AIU \(SettingsView.version)",
                                detail: store.update.isUnchecked ? nil : store.update.summary,
                                detailColor: store.update.isAvailable ? .accentColor : nil) {
                        Button(store.checkingUpdate ? "Checking…" : "Check Now") {
                            Task { await store.checkForUpdates(force: true) }
                        }
                        .disabled(store.checkingUpdate)
                    }
                    if store.update.isAvailable, let command = store.update.command, !command.isEmpty {
                        SettingsRow(symbol: "chevron.left.forwardslash.chevron.right", title: "Install the update") {
                            if let raw = store.update.url, let url = URL(string: raw) {
                                Link("Release notes", destination: url)
                            }
                        } below: {
                            HStack(spacing: 8) {
                                Text(command)
                                    .font(.system(.callout, design: .monospaced))
                                    .textSelection(.enabled)
                                    .lineLimit(1)
                                    .truncationMode(.middle)
                                    .padding(.horizontal, 10)
                                    .padding(.vertical, 6)
                                    .frame(maxWidth: .infinity, alignment: .leading)
                                    .background(Color.primary.opacity(0.06), in: .rect(cornerRadius: 8))
                                Button {
                                    NSPasteboard.general.clearContents()
                                    NSPasteboard.general.setString(command, forType: .string)
                                    copiedCommand = true
                                    Task { try? await Task.sleep(for: .seconds(2)); copiedCommand = false }
                                } label: {
                                    Image(systemName: copiedCommand ? "checkmark" : "document.on.document")
                                }
                                .help("Copy the command")
                            }
                        }
                    }
                }

                SettingsSection("About") {
                    SettingsRow(symbol: "info.circle", title: "Trademarks", detail: SettingsView.trademarkNotice) {
                        EmptyView()
                    }
                    SettingsRow(symbol: "xmark.circle", title: "Quit AIU",
                                detail: "Stops the menu bar icon and automatic refreshes.") {
                        Button("Quit") { NSApp.terminate(nil) }
                    }
                }
            }
            .toggleStyle(.switch)
            .labelsHidden()
            .buttonStyle(.glass)
            .frame(maxWidth: 680)
            .frame(maxWidth: .infinity)
            .padding(.top, 8)
        }
        .task {
            launchAtLogin = AppPreference.launchesAtLogin
            link = await CLILink.run("status")
            if store.update.isUnchecked { await store.checkForUpdates() }
        }
    }

    /// One line from first paint to the `aiu link status` answer, so the row never
    /// changes height: the most useful fact wins, and a long path truncates in the middle.
    private var terminalDetail: String {
        if let error = link.error { return error }
        if link.isInstalled && !link.onPath { return "~/.local/bin is not on your PATH. Add it in your shell profile." }
        guard !link.detail.isEmpty else { return "Adds ~/.local/bin/aiu for the terminal" }
        return link.detail.replacingOccurrences(of: NSHomeDirectory(), with: "~")
    }
}

struct SettingsSection<Content: View>: View {
    let title: String
    @ViewBuilder var content: Content

    init(_ title: String, @ViewBuilder content: () -> Content) {
        self.title = title
        self.content = content()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(title)
                .font(.title3.weight(.semibold))
                .padding(.leading, 4)
            VStack(spacing: 0) {
                Group(subviews: content) { rows in
                    ForEach(rows) { row in
                        if row.id != rows.first?.id {
                            Divider().padding(.leading, 58).padding(.trailing, 18)
                        }
                        row
                    }
                }
            }
            .background(DashPalette.card, in: .rect(cornerRadius: 18, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: 18, style: .continuous)
                    .strokeBorder(DashPalette.border, lineWidth: 1)
            }
        }
    }
}

struct SettingsRow<Accessory: View, Below: View>: View {
    let symbol: String
    let title: String
    var detail: String?
    var detailColor: Color?
    var detailLineLimit: Int?
    @ViewBuilder var accessory: Accessory
    @ViewBuilder var below: Below

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 14) {
                Image(systemName: symbol)
                    .font(.system(size: 17))
                    .foregroundStyle(.secondary)
                    .frame(width: 26)
                VStack(alignment: .leading, spacing: 3) {
                    Text(title).font(.system(size: 14))
                    if let detail, !detail.isEmpty {
                        Text(detail)
                            .font(.callout)
                            .foregroundStyle(detailColor ?? .secondary)
                            .lineLimit(detailLineLimit)
                            .truncationMode(.middle)
                            .fixedSize(horizontal: false, vertical: true)
                            .textSelection(.enabled)
                            .help(detailLineLimit == nil ? "" : detail)
                    }
                }
                Spacer(minLength: 16)
                accessory
            }
            below.padding(.leading, 40)
        }
        .padding(.horizontal, 18)
        .padding(.vertical, 13)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(.rect)
    }
}

extension SettingsRow where Below == EmptyView {
    init(symbol: String, title: String, detail: String? = nil, detailColor: Color? = nil,
         detailLineLimit: Int? = nil, @ViewBuilder accessory: () -> Accessory) {
        self.init(symbol: symbol, title: title, detail: detail, detailColor: detailColor,
                  detailLineLimit: detailLineLimit, accessory: accessory, below: { EmptyView() })
    }
}
