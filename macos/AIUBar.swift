// AIU.app — a Liquid Glass menu bar panel for aiu.
//
// This is only a front end. Every number comes from `aiu --json`, and every action
// (switch, sign in, track, remove) runs the aiu binary bundled beside this one, so the
// Go core stays the single owner of tokens, the request throttle and the cache.

import AppKit
import ServiceManagement
import SwiftUI

// MARK: - Logos

@MainActor
enum Logo {
    private static var cache: [Provider: NSImage] = [:]

    /// The brand mark as a template image, so it follows the menu bar and panel tint.
    static func image(_ provider: Provider) -> NSImage {
        if let cached = cache[provider] { return cached }
        let url = Bundle.main.url(forResource: provider.logoResource, withExtension: "svg")
        let image = url.flatMap { NSImage(contentsOf: $0) } ?? NSImage(systemSymbolName: "circle", accessibilityDescription: nil)!
        image.isTemplate = true
        cache[provider] = image
        return image
    }
}

struct LogoView: View {
    let provider: Provider
    var size: CGFloat = 14
    var color: Color?
    var body: some View {
        Image(nsImage: Logo.image(provider))
            .resizable()
            .renderingMode(.template)
            .interpolation(.high)
            .frame(width: size, height: size)
            .foregroundStyle(color.map(AnyShapeStyle.init) ?? AnyShapeStyle(.primary))
            .accessibilityLabel(provider.name)
    }
}

// MARK: - CLI bridge

struct CLIResult: Sendable {
    let status: Int32
    let stdout: Data
    let stderr: String

    /// The last `error: …` line aiu printed, without the prefix.
    var message: String {
        let lines = stderr.split(separator: "\n").map(String.init)
        let error = lines.last { $0.hasPrefix("error: ") } ?? lines.last ?? "aiu exited with status \(status)"
        return error.replacingOccurrences(of: "error: ", with: "")
    }
}

private final class DataBox: @unchecked Sendable {
    var data = Data()
}

enum CLI {
    /// The Go binary ships inside the bundle, next to this executable.
    static var executable: URL { Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/aiu") }

    static func makeProcess(_ arguments: [String]) -> Process {
        let process = Process()
        process.executableURL = executable
        process.arguments = arguments
        var env = ProcessInfo.processInfo.environment
        env["NO_COLOR"] = "1"
        process.environment = env
        process.standardInput = FileHandle.nullDevice
        return process
    }

    static func run(_ arguments: [String]) async -> CLIResult {
        await withCheckedContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                let process = makeProcess(arguments)
                let out = Pipe(), err = Pipe()
                process.standardOutput = out
                process.standardError = err
                do {
                    try process.run()
                } catch {
                    continuation.resume(returning: CLIResult(status: -1, stdout: Data(), stderr: "error: \(error.localizedDescription)"))
                    return
                }
                // Drain both pipes at once so a full stderr can never block stdout.
                let errBox = DataBox()
                let group = DispatchGroup()
                group.enter()
                DispatchQueue.global().async {
                    errBox.data = err.fileHandleForReading.readDataToEndOfFile()
                    group.leave()
                }
                let outData = out.fileHandleForReading.readDataToEndOfFile()
                group.wait()
                process.waitUntilExit()
                continuation.resume(returning: CLIResult(status: process.terminationStatus, stdout: outData, stderr: String(decoding: errBox.data, as: UTF8.self)))
            }
        }
    }
}

// MARK: - Store

@MainActor
@Observable
final class Store {
    var accounts: [Account] = []
    var lastError: String?
    var updatedAt: Date?
    var loading = false
    var resetBusyAccounts: Set<String> = []
    var notice: String?
    // A Codex switch can wait for the daemon to stop running turns.
    var switching = false
    var barImage: NSImage = Store.placeholderImage()

    // Sign-in in progress
    var loginProvider: Provider?
    var loginAccount: Account?
    var loginURL: URL?
    var loginOutput = ""

    // Keychain onboarding
    var keychain: [KeychainAccess.Item] = []
    var keychainError: String?
    var keychainBusy: String?
    var keychainAttempted: Set<String> = []
    /// While the onboarding window is up, nothing else reads the Keychain, so the
    /// first prompt the user sees is the one the window has just explained.
    var onboardingOpen = false
    /// No usage is read until `start()` has checked the Keychain, so macOS cannot
    /// prompt before the onboarding window has explained why.
    @ObservationIgnored private var keychainChecked = false
    var needsKeychainApproval: Bool { keychain.contains(where: \.needsApproval) }

    var refreshMinutes: Int {
        didSet {
            UserDefaults.standard.set(refreshMinutes, forKey: "refreshMinutes")
            scheduleTimer()
        }
    }

    var update = UpdateCheck.State()
    var checkingUpdate = false

    var autoCheckUpdates: Bool {
        didSet {
            UserDefaults.standard.set(autoCheckUpdates, forKey: "autoCheckUpdates")
            scheduleUpdateTimer()
            if autoCheckUpdates { Task { await checkForUpdates() } }
        }
    }

    @ObservationIgnored private var timer: Timer?
    @ObservationIgnored private var resetTimer: Timer?
    @ObservationIgnored private var updateTimer: Timer?
    @ObservationIgnored private var loginProcess: Process?
    @ObservationIgnored private var activeObserver: NSObjectProtocol?

    init() {
        let saved = UserDefaults.standard.integer(forKey: "refreshMinutes")
        refreshMinutes = saved >= 5 ? saved : 5
        // On by default: the check is one cached request every six hours, it reaches
        // only GitHub's public release endpoint, and it never installs anything.
        autoCheckUpdates = UserDefaults.standard.object(forKey: "autoCheckUpdates") as? Bool ?? true
        scheduleTimer()
        scheduleUpdateTimer()
        activeObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self, self.keychainChecked, !self.loading else { return }
                await self.refresh()
            }
        }
        Task { await start() }
        if autoCheckUpdates { Task { await checkForUpdates() } }
    }

    /// The Go side caches for six hours, so checking on that cadence is as often as it
    /// can tell us anything new. A machine left running still notices a release the day
    /// it lands.
    private func scheduleUpdateTimer() {
        updateTimer?.invalidate()
        updateTimer = nil
        guard autoCheckUpdates else { return }
        updateTimer = Timer.scheduledTimer(withTimeInterval: 6 * 60 * 60, repeats: true) { [weak self] _ in
            Task { @MainActor in await self?.checkForUpdates() }
        }
    }

    /// force skips the shared cache — what the Check Now button does, and nothing else.
    func checkForUpdates(force: Bool = false) async {
        if checkingUpdate { return }
        checkingUpdate = true
        defer { checkingUpdate = false }
        update = await UpdateCheck.run(force: force)
    }

    private func scheduleTimer() {
        timer?.invalidate()
        timer = Timer.scheduledTimer(withTimeInterval: TimeInterval(refreshMinutes * 60), repeats: true) { [weak self] _ in
            Task { @MainActor in await self?.refresh() }
        }
    }

    /// Refetches once the next window resets. aiu spaces each account's requests 5 minutes
    /// apart and answers from its cache until then, so firing sooner would show the old numbers.
    private func scheduleResetRefresh() {
        resetTimer?.invalidate()
        let now = Date()
        guard let next = accounts.flatMap(\.windows).compactMap(\.resetsAt).filter({ $0 > now }).min() else { return }
        let spacingClears = (updatedAt ?? now).addingTimeInterval(5 * 60 + 5)
        let fireAt = max(next.addingTimeInterval(15), spacingClears)
        resetTimer = Timer.scheduledTimer(withTimeInterval: fireAt.timeIntervalSince(now), repeats: false) { [weak self] _ in
            Task { @MainActor in await self?.refresh() }
        }
    }

    func group(_ provider: Provider) -> [Account] { accounts.filter { $0.kind == provider } }

    /// The account the menu bar summarises: the one the CLI is signed in as, else the one with most headroom.
    func headline(_ provider: Provider) -> Account? {
        let usable = group(provider).filter { $0.error == nil }
        return usable.first { $0.active } ?? usable.min { $0.tightest < $1.tightest }
    }

    /// The account to work in next. aiu ranks them — 5h window free, flagship model still
    /// there, most weekly capacity for the plan — so the app and the CLI never disagree.
    func recommended(_ provider: Provider) -> Account? {
        group(provider).first { $0.recommended == true }
    }

    /// Every account for a provider in that same ranking, best first: what the switcher lists.
    func ranked(_ provider: Provider) -> [Account] {
        group(provider).sorted { ($0.rank ?? .max) < ($1.rank ?? .max) }
    }

    /// Checks the Keychain first, without prompting, so an approval macOS would ask
    /// for is explained in the onboarding window before anything triggers it.
    private func start() async {
        if ProcessInfo.processInfo.environment["AIU_JSON_FIXTURE"] == nil {
            await checkKeychain()
            keychainChecked = true
            if keychain.contains(where: \.certainlyPrompts) {
                OnboardingWindow.show(self)
                return
            }
        }
        keychainChecked = true
        await refresh()
    }

    func checkKeychain() async {
        let report = await KeychainAccess.status()
        keychain = report.items
        if report.items.isEmpty { keychainError = report.error }
    }

    /// Runs the read that makes macOS ask, then rechecks: choosing Allow instead of
    /// Always Allow succeeds once but leaves the item still needing approval.
    func allowKeychain(_ id: String) async {
        guard keychainBusy == nil else { return }
        keychainBusy = id
        defer { keychainBusy = nil }
        let report = await KeychainAccess.allow(id)
        keychainAttempted.insert(id)
        keychainError = report.error
        if !report.items.isEmpty { keychain = report.items }
    }

    /// Cheap to call often: aiu answers from its cache until an account's 5-minute spacing has passed.
    func refresh() async {
        guard keychainChecked, !loading, !onboardingOpen else { return }
        loading = true
        defer { loading = false }
        // Development aid: render a saved `aiu --json` instead of calling the CLI.
        if let fixture = ProcessInfo.processInfo.environment["AIU_JSON_FIXTURE"],
           let data = FileManager.default.contents(atPath: fixture) {
            decode(data)
            return
        }
        let result = await CLI.run(["--json"])
        guard result.status == 0 else {
            lastError = result.message
            return
        }
        decode(result.stdout)
    }

    private func decode(_ data: Data) {
        do {
            accounts = try AIUJSON.decoder().decode([Account].self, from: data)
            lastError = nil
            updatedAt = Date()
            barImage = renderBarImage()
            scheduleResetRefresh()
        } catch {
            lastError = "Could not read aiu output: \(error.localizedDescription)"
        }
    }

    func refreshIfStale() {
        if let updatedAt, Date().timeIntervalSince(updatedAt) < 60 { return }
        Task { await refresh() }
    }

    private func flash(_ message: String) {
        notice = message
        Task {
            try? await Task.sleep(for: .seconds(4))
            if notice == message { notice = nil }
        }
    }

    func switchTo(_ account: Account) async {
        let switchMessage = account.kind == .codex
            ? "\(account.email)\n\nIf the account changes, AIU restarts a running Codex daemon. All connected terminals reconnect, and current turns are interrupted. If turns are still running, this can take a minute. Standalone sessions still need to exit and resume with codex resume --last --no-daemon (omit the flag on older versions)."
            : "\(account.email)\n\nClaude Code will use this account when it next reads its credentials."
        guard !switching, confirm(
            title: "Switch \(account.kind.client) to \(account.label)?",
            message: switchMessage,
            action: "Switch"
        ) else { return }
        switching = true
        defer { switching = false }
        if account.kind == .codex {
            notice = "Switching Codex to \(account.label)… restarting the Codex daemon."
        }
        let result = await CLI.run(["switch", account.id, "--json"])
        if notice?.hasPrefix("Switching Codex") == true { notice = nil }
        if result.status == 0 {
            let outcome: SwitchOutcome
            do {
                outcome = try AIUJSON.decoder().decode(SwitchOutcome.self, from: result.stdout)
            } catch {
                await refresh()
                lastError = "Login saved, but the switch result could not be read: \(error.localizedDescription)"
                return
            }
            await refresh()
            if let daemon = outcome.codexDaemon {
                if daemon.status == "restarted" {
                    flash("Codex switched to \(account.label). Terminals reconnecting.")
                } else if outcome.alreadyActive {
                    flash("Codex login already saved for \(account.label). Daemon unchanged.")
                } else {
                    flash("Codex login saved for \(account.label). Restart standalone sessions to use it.")
                }
                if daemon.warning { lastError = daemon.message }
            } else {
                flash("Claude Code now uses \(account.label)")
            }
        } else {
            lastError = result.message
        }
    }

    func track(_ provider: Provider, label: String) async {
        var args = ["add", "--provider", provider.rawValue]
        if !label.isEmpty { args += ["--label", label] }
        let result = await CLI.run(args)
        if result.status == 0 {
            if provider == .antigravity {
                flash("Antigravity CLI statusLine hook enabled")
            } else {
                flash("Tracking \(provider.client)'s current account")
            }
            await refresh()
        } else {
            lastError = result.message
        }
    }

    func remove(_ account: Account) async {
        guard confirm(
            title: "Remove \(account.label)?",
            message: "Forget \(account.email) and delete its stored tokens. \(account.kind.client)'s own login is not touched.",
            action: "Remove"
        ) else { return }
        let result = await CLI.run(["remove", account.id])
        if result.status == 0 {
            flash("Removed \(account.label)")
            await refresh()
        } else {
            lastError = result.message
        }
    }

    func loadResetDetails(_ account: Account) async {
        guard resetBusyAccounts.insert(account.id).inserted else { return }
        defer { resetBusyAccounts.remove(account.id) }
        let result = await CLI.run(["resets", account.id, "--json"])
        await refresh()
        if result.status != 0 { lastError = result.message }
    }

    func redeemReset(_ account: Account, creditID: String? = nil) async {
        guard !resetBusyAccounts.contains(account.id) else { return }
        let pending = account.bankedResets?.pendingRequest
        let selectedCredit = pending?.creditId ?? creditID
        let message = pending == nil
            ? "This spends one banked Codex reset and moves the weekly reset date. The provider chooses which windows to reset."
            : "This retries the same pending request. Its earlier outcome is uncertain; retrying cannot create a new reset intent."
        guard confirm(title: pending == nil ? "Use a banked reset for \(account.label)?" : "Retry pending reset for \(account.label)?",
                      message: message, action: pending == nil ? "Use Reset" : "Retry") else { return }
        guard resetBusyAccounts.insert(account.id).inserted else { return }
        defer { resetBusyAccounts.remove(account.id) }
        let requestID = pending?.requestId ?? UUID().uuidString.lowercased()
        var args = ["reset", account.id, "--yes", "--request-id", requestID]
        if let selectedCredit, !selectedCredit.isEmpty { args += ["--credit-id", selectedCredit] }
        let result = await CLI.run(args)
        await refresh()
        if result.status == 0 {
            flash("Codex reset request completed for \(account.label)")
        } else {
            lastError = result.message
        }
    }

    func configureAutoReset(_ account: Account, enabled: Bool? = nil, threshold: Int? = nil) async {
        guard enabled != nil || threshold != nil, !resetBusyAccounts.contains(account.id) else { return }
        if enabled == true {
            guard confirm(title: "Enable automatic resets for \(account.label)?",
                          message: "AIU will spend a banked reset when a fresh Codex usage reading reaches the saved remaining-quota threshold.",
                          action: "Enable") else { return }
        }
        guard resetBusyAccounts.insert(account.id).inserted else { return }
        defer { resetBusyAccounts.remove(account.id) }
        var args = ["auto-reset", account.id]
        if let enabled { args += ["--enabled", enabled ? "true" : "false"] }
        if let threshold { args += ["--threshold", String(threshold)] }
        let result = await CLI.run(args)
        await refresh()
        if result.status == 0 {
            flash("Automatic reset settings saved for \(account.label)")
        } else {
            lastError = result.message
        }
    }

    /// Runs `aiu login --no-open` and surfaces its URL, so the user can open it in a
    /// private window when the browser is signed in to another account.
    func beginLogin(_ provider: Provider, label: String, account: Account? = nil) {
        cancelLogin()
        var args = ["login", "--no-open", "--provider", provider.rawValue]
        if let account { args += [account.id] }
        if !label.isEmpty { args += ["--label", label] }
        let process = CLI.makeProcess(args)
        let out = Pipe(), err = Pipe()
        process.standardOutput = out
        process.standardError = err
        let errBox = DataBox()
        out.fileHandleForReading.readabilityHandler = { [weak self, weak process] handle in
            let text = String(decoding: handle.availableData, as: UTF8.self)
            guard !text.isEmpty else { return }
            Task { @MainActor [weak self, weak process] in
                guard let self, let process, self.loginProcess === process else { return }
                self.loginOutput += text
                if self.loginURL == nil, let range = self.loginOutput.range(of: #"https://\S+"#, options: .regularExpression) {
                    self.loginURL = URL(string: String(self.loginOutput[range]))
                    if let url = self.loginURL { NSWorkspace.shared.open(url) }
                }
            }
        }
        err.fileHandleForReading.readabilityHandler = { handle in errBox.data.append(handle.availableData) }
        process.terminationHandler = { [weak self] finished in
            out.fileHandleForReading.readabilityHandler = nil
            err.fileHandleForReading.readabilityHandler = nil
            let status = finished.terminationStatus
            let stderr = String(decoding: errBox.data, as: UTF8.self)
            Task { @MainActor [weak self] in
                guard let self, self.loginProcess === finished else { return }
                self.loginProcess = nil
                self.loginProvider = nil
                self.loginAccount = nil
                self.loginURL = nil
                if status == 0 {
                    let added = self.loginOutput.split(separator: "\n").first { $0.contains("✔") }
                    self.flash(added.map { String($0).replacingOccurrences(of: "✔ ", with: "").capitalizedFirst } ?? "Signed in")
                    await self.refresh()
                } else if status != 130 && status != 2 {
                    self.lastError = CLIResult(status: status, stdout: Data(), stderr: stderr).message
                }
                self.loginOutput = ""
            }
        }
        do {
            try process.run()
            loginProcess = process
            loginProvider = provider
            loginAccount = account
            lastError = nil
        } catch {
            lastError = error.localizedDescription
        }
    }

    func cancelLogin() {
        loginProcess?.interrupt() // SIGINT: aiu closes its callback listener and exits
        loginProcess = nil
        loginProvider = nil
        loginAccount = nil
        loginURL = nil
        loginOutput = ""
    }

    private func confirm(title: String, message: String, action: String) -> Bool {
        NSApp.activate()
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = message
        alert.addButton(withTitle: action)
        alert.addButton(withTitle: "Cancel")
        return alert.runModal() == .alertFirstButtonReturn
    }

    // MARK: Menu bar label

    private static func placeholderImage() -> NSImage {
        let image = NSImage(systemSymbolName: "gauge.with.needle", accessibilityDescription: "aiu")!
        image.isTemplate = true
        return image
    }

    /// Logo + tightest percentage per provider, rendered once as a template image so it
    /// tints exactly like system menu bar items.
    private func renderBarImage() -> NSImage {
        let items = Provider.allCases.compactMap { provider in headline(provider).map { (provider, $0.tightest) } }
        guard !items.isEmpty else { return Store.placeholderImage() }
        let content = HStack(spacing: 8) {
            ForEach(items, id: \.0) { provider, percent in
                HStack(spacing: 3) {
                    LogoView(provider: provider, size: 13)
                    Text("\(Int(percent.rounded()))%")
                        .font(.system(size: 12.5, weight: .semibold))
                        .monospacedDigit()
                }
            }
        }
        .foregroundStyle(.black)
        .frame(height: 18)
        let renderer = ImageRenderer(content: content)
        renderer.scale = NSScreen.main?.backingScaleFactor ?? 2
        guard let image = renderer.nsImage else { return Store.placeholderImage() }
        image.isTemplate = true
        return image
    }
}

extension String {
    var capitalizedFirst: String { prefix(1).uppercased() + dropFirst() }
}

// MARK: - Formatting

func compactInterval(until date: Date, from now: Date = Date()) -> String {
    let seconds = Int(date.timeIntervalSince(now))
    guard seconds > 0 else { return "now" }
    let minutes = (seconds + 30) / 60
    let days = minutes / 1440, hours = (minutes % 1440) / 60, mins = minutes % 60
    if days > 0 { return "\(days)d \(hours)h" }
    if hours > 0 { return "\(hours)h \(mins)m" }
    return "\(mins)m"
}

// MARK: - Colour

/// The panel has exactly one colour, and it is the system's. Taking it from
/// `Color.accentColor` means it follows System Settings → Appearance → Accent — Apple
/// blue unless the user chose otherwise — and tracks Dark Mode and Increase Contrast
/// without us doing anything.
///
/// Everything else stays monochrome on purpose. The accent is the panel's one piece of
/// punctuation: it says which account is live. Colouring the bars and percentages too
/// would bury that under a wall of tinting, and the numbers already carry their own
/// weight.
enum Palette {
    /// The live account's dot, and the tint on the card holding it.
    static let accent = Color.accentColor
}

// MARK: - Views

struct UsageBar: View {
    let percent: Double

    /// Monochrome: the fill gets denser as usage rises instead of changing colour.
    private var fillOpacity: Double {
        switch percent {
        case 80...: 0.95
        case 60..<80: 0.75
        default: 0.55
        }
    }

    var body: some View {
        GeometryReader { geometry in
            ZStack(alignment: .leading) {
                // Color.primary, not the .primary style: glass would make the latter vibrant and wash it out.
                Capsule().fill(Color.primary.opacity(0.14))
                Capsule()
                    .fill(Color.primary.opacity(fillOpacity))
                    .frame(width: max(percent > 0 ? 4 : 0, geometry.size.width * min(percent, 100) / 100))
            }
        }
        .frame(height: 6)
        .animation(.smooth, value: percent)
    }
}

struct WindowRow: View {
    let window: UsageWindow

    var body: some View {
        HStack(spacing: 10) {
            Text(window.shortLabel)
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(width: 64, alignment: .leading)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
            UsageBar(percent: window.percent)
            Text("\(Int(window.percent.rounded()))%")
                .font(.caption.weight(window.percent >= 80 ? .bold : .medium))
                .monospacedDigit()
                .frame(width: 34, alignment: .trailing)
            TimelineView(.everyMinute) { context in
                Text(window.resetsAt.map { compactInterval(until: $0, from: context.date) } ?? "")
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
                    .monospacedDigit()
            }
            .frame(width: 46, alignment: .trailing)
        }
        .help(window.resetsAt.map { "\(window.label) resets \($0.formatted(date: .abbreviated, time: .shortened))" } ?? window.label)
    }
}

/// One account inside a card: header, subtitle and its windows. `showsAddress` is off
/// when the card's header already names the address, and the organization names the row.
struct AccountBody: View {
    @Environment(Store.self) private var store
    let account: Account
    var showsAddress = true
    @State private var showingBankedResets = false

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                LiveDot(on: account.active)
                    .help(account.active ? "Active in \(account.kind.client)" : "Not active")
                Text(account.label)
                    .font(.system(.body, weight: .semibold))
                    .lineLimit(1)
                if let tier = account.tier, !tier.isEmpty {
                    Text(tier)
                        .font(.caption2.weight(.medium))
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, 6)
                        .padding(.vertical, 2)
                        .background(.primary.opacity(0.07), in: .capsule)
                }
                Spacer(minLength: 4)
                if let count = account.bankedResets?.availableCount, count > 0 {
                    Image(systemName: "arrow.counterclockwise.circle.fill")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .help("\(count) banked reset\(count == 1 ? "" : "s") available")
                }
                actions
            }
            // Top level: the address. Nested under an address: the organization.
            Text(showsAddress ? account.email : (account.distinctOrgName ?? "Personal"))
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.middle)

            if let error = account.error {
                Label(error, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(3)
            } else {
                VStack(spacing: 6) {
                    ForEach(account.windows, id: \.key) { WindowRow(window: $0) }
                }
                .padding(.top, 2)
            }

            if account.login.state != "ok" || account.stale != nil {
                VStack(alignment: .leading, spacing: 2) {
                    if account.login.state != "ok" {
                        Label(account.login.message, systemImage: "key")
                    }
                    if let stale = account.stale {
                        Label(stale, systemImage: "clock.arrow.circlepath")
                    }
                }
                .font(.caption2)
                .foregroundStyle(.secondary)
                .lineLimit(2)
            }
            if account.needsLogin && account.kind.supportsLogin {
                Button("Relink with browser", systemImage: "globe") {
                    store.beginLogin(account.kind, label: "", account: account)
                }
                .buttonStyle(.glass)
                .disabled(store.loginProvider != nil)
            }
        }
    }

    private var actions: some View {
        Menu {
            if account.canSwitch && !account.active {
                Button("Switch \(account.kind.client) to This Account") { Task { await store.switchTo(account) } }
                    .disabled(store.switching)
            }
            if account.kind.supportsLogin {
                Button("Relink with Browser…", systemImage: "globe") {
                    store.beginLogin(account.kind, label: "", account: account)
                }
                .disabled(store.loginProvider != nil)
            }
            if let resets = account.bankedResets {
                Button {
                    showingBankedResets = true
                } label: {
                    Label(resets.availableCount.map { "Banked resets (\($0))" } ?? "Banked resets",
                          systemImage: "arrow.counterclockwise.circle")
                }
            }
            Divider()
            Button("Remove…", role: .destructive) { Task { await store.remove(account) } }
        } label: {
            Image(systemName: "ellipsis")
                .font(.system(size: 12, weight: .semibold))
                .frame(width: 22, height: 22)
                .contentShape(.circle)
        }
        .menuStyle(.button)
        .menuIndicator(.hidden)
        .buttonStyle(.glass)
        .buttonBorderShape(.circle)
        .wrapsVertically()
        .popover(isPresented: $showingBankedResets, arrowEdge: .leading) {
            if let resets = account.bankedResets {
                BankedResetControls(account: account, resets: resets)
                    .environment(store)
            }
        }
    }
}

struct BankedResetControls: View {
    @Environment(Store.self) private var store
    let account: Account
    let resets: BankedResets
    var embedded = false
    @State private var threshold = 1

    private var busy: Bool { store.resetBusyAccounts.contains(account.id) }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Label("Banked resets", systemImage: "arrow.counterclockwise.circle")
                    .font(.headline)
                Spacer()
                Text(resets.availableCount.map(String.init) ?? "Unknown")
                    .foregroundStyle(.secondary)
            }
            Divider()
            VStack(alignment: .leading, spacing: 8) {
                if let status = resets.autoResetStatus, !status.isEmpty {
                    Text(status).foregroundStyle(.secondary)
                }
                if let stale = resets.stale, !stale.isEmpty {
                    Label(stale, systemImage: "clock.arrow.circlepath")
                        .foregroundStyle(.secondary)
                }
                if let error = resets.error, !error.isEmpty {
                    Label(error, systemImage: "exclamationmark.triangle")
                        .foregroundStyle(.secondary)
                }
                if let pending = resets.pendingRequest {
                    Text("Pending request \(pending.requestId)")
                        .textSelection(.enabled)
                        .foregroundStyle(.secondary)
                    Button("Retry same request") { Task { await store.redeemReset(account) } }
                        .disabled(busy)
                } else {
                    Button("Use one reset…") { Task { await store.redeemReset(account) } }
                        .disabled(busy || !resets.canRedeem)
                }
                Button("Load credit details") { Task { await store.loadResetDetails(account) } }
                    .disabled(busy)
                if let credits = resets.credits {
                    ForEach(credits) { credit in
                        VStack(alignment: .leading, spacing: 2) {
                            Text(credit.title.isEmpty ? credit.id : credit.title)
                                .fontWeight(.medium)
                            Text("\(credit.status) · expires \(expiry(credit.expiresAt))")
                                .foregroundStyle(.secondary)
                            if credit.canRedeem && resets.canRedeem && resets.pendingRequest == nil {
                                Button("Use this credit…") {
                                    Task { await store.redeemReset(account, creditID: credit.id) }
                                }.disabled(busy)
                            }
                        }
                    }
                }
                Divider()
                HStack {
                    Text("Automatic reset")
                    Spacer()
                    Button(resets.autoReset ? "Turn off" : "Turn on…") {
                        Task { await store.configureAutoReset(account, enabled: !resets.autoReset) }
                    }.disabled(busy)
                }
                Stepper("At \(threshold)% remaining", value: $threshold, in: 0...99)
                Button("Save threshold") {
                    Task { await store.configureAutoReset(account, threshold: threshold) }
                }
                .disabled(busy || threshold == resets.autoResetThresholdPercent)
            }
            .font(.caption)
        }
        .padding(embedded ? 0 : 14)
        .frame(width: embedded ? nil : 300)
        .onAppear { threshold = resets.autoResetThresholdPercent }
        .onChange(of: resets.autoResetThresholdPercent) { _, value in threshold = value }
    }

    private func expiry(_ raw: String?) -> String {
        guard let raw, !raw.isEmpty else { return "not reported" }
        let formatter = ISO8601DateFormatter()
        guard let date = formatter.date(from: raw) else { return raw }
        return date.formatted(date: .abbreviated, time: .omitted)
    }
}

/// The account each CLI is signed in as. The card carries a tint for "this one", the
/// dot says which row inside it — so a nested organization needs no rail of its own.
struct LiveDot: View {
    let on: Bool

    var body: some View {
        Circle()
            .fill(on ? Palette.accent : Color.primary.opacity(0.25))
            .frame(width: 7, height: 7)
            .overlay(Circle().stroke(Palette.accent.opacity(on ? 0.3 : 0), lineWidth: 3))
            .shadow(color: Palette.accent.opacity(on ? 0.6 : 0), radius: 4)
            .padding(.trailing, on ? 2 : 0)
    }
}

struct AccountCard: View {
    let account: Account

    var body: some View {
        AccountBody(account: account)
            .padding(12)
            .cardSurface(active: account.active)
    }
}

/// Several organizations on one address: one card, headed by the address, with each
/// organization's own limits nested inside it.
struct GroupedAccountCard: View {
    let email: String
    let accounts: [Account]

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 8) {
                LiveDot(on: accounts.contains(where: \.active))
                Text(email)
                    .font(.system(.body, weight: .semibold))
                    .lineLimit(1)
                    .truncationMode(.middle)
                Spacer(minLength: 4)
            }
            ForEach(Array(accounts.enumerated()), id: \.element.id) { index, account in
                if index > 0 { Divider().opacity(0.35) }
                AccountBody(account: account, showsAddress: false)
                    .padding(.leading, 12)
            }
        }
        .padding(12)
        .cardSurface(active: accounts.contains(where: \.active))
    }
}

struct ProviderSection: View {
    @Environment(Store.self) private var store
    let provider: Provider

    var body: some View {
        let accounts = store.group(provider)
        if !accounts.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                HStack(spacing: 6) {
                    LogoView(provider: provider, size: 13)
                    Text(provider.name)
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(.secondary)
                    Spacer()
                }
                .padding(.horizontal, 4)
                ForEach(groupedByAddress(accounts), id: \.0) { email, group in
                    if group.count == 1 {
                        AccountCard(account: group[0])
                    } else {
                        GroupedAccountCard(email: email, accounts: group)
                    }
                }
            }
        }
    }
}

/// The state of play: who each CLI is signed in as, how much of its tightest window is
/// gone, and which account has the most room left.
struct SummaryCard: View {
    @Environment(Store.self) private var store

    var body: some View {
        let providers = Provider.allCases.filter { !store.group($0).isEmpty }
        VStack(alignment: .leading, spacing: 8) {
            ForEach(Array(providers.enumerated()), id: \.element.id) { index, provider in
                if index > 0 { Divider().opacity(0.35) }
                row(provider)
            }
        }
        .padding(12)
        .cardSurface()
    }

    @ViewBuilder
    private func row(_ provider: Provider) -> some View {
        let active = store.group(provider).first(where: \.active)
        let best = store.recommended(provider)
        let summaryAccount = active ?? best ?? store.headline(provider)
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                LogoView(provider: provider, size: 13)
                if provider.supportsSwitch {
                    switcher(provider, active: active)
                } else {
                    Text(summaryAccount?.label ?? provider.name)
                        .font(.system(.body, weight: .semibold))
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .help("Read-only via \(provider.client) statusLine")
                }
                Spacer(minLength: 4)
                if let account = summaryAccount {
                    Text("\(Int(account.tightest.rounded()))%")
                        .font(.title3.weight(.semibold))
                        .monospacedDigit()
                        .foregroundStyle(account.tightest >= 80 ? .primary : .secondary)
                }
            }
            if let display = active ?? (!provider.supportsSwitch ? summaryAccount : nil) {
                TimelineView(.everyMinute) { context in
                    Text(limitText(display, now: context.date))
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                }
                .padding(.leading, 21)
            }
            if let best {
                hint(best, active: active)
            }
        }
    }

    /// The account name doubles as the switcher: every account for this provider in aiu's
    /// order, so any of them is two clicks away without the card growing to hold them.
    private func switcher(_ provider: Provider, active: Account?) -> some View {
        Menu {
            Section("Switch \(provider.client) to") {
                ForEach(store.ranked(provider)) { account in
                    Button {
                        Task { await store.switchTo(account) }
                    } label: {
                        Label(menuTitle(account), systemImage: menuSymbol(account))
                    }
                    .disabled(account.active || !account.canSwitch || store.switching)
                }
            }
        } label: {
            Text(active?.label ?? "choose account")
                .font(.system(.body, weight: .semibold))
                .lineLimit(1)
                .truncationMode(.middle)
                .frame(maxWidth: 205, alignment: .leading)
        }
        .menuStyle(.button)
        .buttonStyle(.glass)
        .help("Switch \(provider.client) to another account")
    }

    /// One menu row: the label, then what the ranking saw. The account in use says so
    /// instead of its numbers, since those are already the row above.
    private func menuTitle(_ account: Account) -> String {
        var detail: [String] = []
        if let tier = account.tier, !tier.isEmpty { detail.append(tier) }
        if account.active {
            detail.append("in use")
        } else if let note = account.note, !note.isEmpty {
            detail.append(note)
        }
        return detail.isEmpty ? account.label : "\(account.label)  ·  \(detail.joined(separator: " · "))"
    }

    private func menuSymbol(_ account: Account) -> String {
        if account.active { return "checkmark" }
        if account.recommended == true { return "star.fill" }
        if account.needsLogin || !account.canSwitch { return "exclamationmark.triangle" }
        if account.spent == true { return "clock" }
        return "circle"
    }

    /// The pick, always on show: what aiu would move to and why, with the switch one click
    /// away. Already on it, or nothing left to move to, and the line simply says so.
    @ViewBuilder
    private func hint(_ best: Account, active: Account?) -> some View {
        let spent = best.allSpent == true
        let onBest = !spent && best.id == active?.id
        HStack(alignment: .top, spacing: 7) {
            Image(systemName: spent ? "clock" : (onBest ? "checkmark" : "star.fill"))
                .font(.system(size: 9, weight: .semibold))
                .foregroundStyle(.secondary)
                .frame(width: 13)
            VStack(alignment: .leading, spacing: 2) {
                Text(spent ? "All spent · \(best.label) back first" :
                     onBest ? "Best available" : "Use next: \(best.label)")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.primary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                if let why = best.why, !why.isEmpty {
                    Text(why)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            }
            Spacer(minLength: 4)
            if !spent && !onBest && best.canSwitch {
                Button("Switch") {
                    Task { await store.switchTo(best) }
                }
                .disabled(store.switching)
                .buttonStyle(.glass)
                .controlSize(.small)
                .font(.caption.weight(.semibold))
                .help("Point \(best.kind.client) at \(best.label) (\(best.email))")
            }
        }
        .padding(.leading, 23)
    }

    /// The window that actually limits the account right now, and when it frees up.
    private func limitText(_ account: Account, now: Date) -> String {
        let windows = account.windows.filter { $0.percent >= account.tightest - 0.01 }
        guard let limiting = windows.first ?? account.windows.first else { return "" }
        guard let resets = limiting.resetsAt else { return limiting.shortLabel }
        return "\(limiting.shortLabel) in \(compactInterval(until: resets, from: now))"
    }
}

/// Accounts by address, in the order they were added.
func groupedByAddress(_ accounts: [Account]) -> [(String, [Account])] {
    var order: [String] = []
    var byEmail: [String: [Account]] = [:]
    for account in accounts {
        if byEmail[account.email] == nil { order.append(account.email) }
        byEmail[account.email, default: []].append(account)
    }
    return order.map { ($0, byEmail[$0] ?? []) }
}

struct AddAccountView: View {
    @Environment(Store.self) private var store
    @State private var provider: Provider = .claude
    @State private var label = ""
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let pending = store.loginProvider {
                waiting(pending)
            } else {
                Picker("Provider", selection: $provider) {
                    ForEach(Provider.allCases) { p in Text(p.name).tag(p) }
                }
                .pickerStyle(.segmented)
                .labelsHidden()

                if provider.supportsLogin {
                    TextField("Label (optional)", text: $label)
                        .textFieldStyle(.roundedBorder)

                    Button {
                        store.beginLogin(provider, label: label)
                    } label: {
                        Label("Sign in with browser", systemImage: "globe")
                            .fontWeight(.semibold)
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(.glass)
                    .controlSize(.large)

                    Button {
                        Task {
                            await store.track(provider, label: label)
                            close()
                        }
                    } label: {
                        Label("Track \(provider.client)'s current login", systemImage: "arrow.down.circle")
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(.glass)
                    .controlSize(.large)

                    Text("Tip: prefer tracking the account \(provider.client) already uses. For another account, copy the sign-in link into a private window.")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                        .wrapsVertically()
                } else {
                    Button {
                        Task {
                            await store.track(provider, label: "")
                            close()
                        }
                    } label: {
                        Label("Enable \(provider.client) hook", systemImage: "waveform.path.ecg")
                            .fontWeight(.semibold)
                            .frame(maxWidth: .infinity)
                    }
                    .buttonStyle(.glass)
                    .controlSize(.large)

                    Text("Configures agy's official statusLine hook in ~/.gemini/antigravity-cli/settings.json. Read-only: no Google credentials are stored or switched, and quota updates automatically while agy runs.")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                        .wrapsVertically()
                }
            }
        }
        .padding(14)
        .cardSurface()
    }

    private func waiting(_ pending: Provider) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            if let account = store.loginAccount {
                Text("Relinking \(account.label)").font(.headline)
                Text(account.email).font(.caption).foregroundStyle(.secondary)
                if let organization = account.distinctOrgName {
                    Text(organization).font(.caption).foregroundStyle(.secondary)
                }
            }
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text("Waiting for \(pending.name) sign-in…")
                    .font(.callout.weight(.medium))
            }
            Text(store.loginAccount == nil
                 ? "Finish signing in in your browser. If it opened the wrong account, copy the link into a private window instead."
                 : "Authorize the account above using its current browser session. If another account opens, copy the link into a private window. Your label will stay the same.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .wrapsVertically()
            HStack {
                if let url = store.loginURL {
                    Button("Copy Link", systemImage: "doc.on.doc") {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(url.absoluteString, forType: .string)
                    }
                    .buttonStyle(.glass)
                }
                Spacer()
                Button("Cancel") { store.cancelLogin() }
                    .buttonStyle(.glass)
            }
        }
    }
}

/// The `aiu` shortcut in ~/.local/bin. The work is done by the bundled binary
/// (`aiu link`), so the terminal and this button share one implementation.
enum CLILink {
    struct State: Decodable, Equatable {
        var state = "missing"
        var path = ""
        var target = ""
        var binary = ""
        var onPath = false
        var error: String?
        var detail = ""

        var isInstalled: Bool { state == "installed" }
        var canInstall: Bool { state != "occupied" }
    }

    static func run(_ action: String) async -> State {
        let result = await CLI.run(["link", action, "--json"])
        if var state = try? JSONDecoder().decode(State.self, from: result.stdout) {
            if state.error == nil && result.status != 0 { state.error = result.message }
            return state
        }
        return State(state: "missing", detail: result.message)
    }
}

/// Whether a newer release exists. The bundled `aiu` does the asking, so GitHub is
/// talked to in one place and the 6-hour cache is shared with the terminal.
enum UpdateCheck {
    struct State: Decodable, Equatable {
        var state = ""
        var current = ""
        var latest: String?
        var url: String?
        var source = "unknown"
        var command: String?
        var checkedAt: Date?
        var cached = false
        var error: String?
        var detail = ""

        var isAvailable: Bool { state == "available" }
        var isDevelopment: Bool { state == "development" }
        /// Nothing has been asked yet, so the pane should say nothing rather than guess.
        var isUnchecked: Bool { state.isEmpty }

        @MainActor var summary: String {
            if isUnchecked { return "AIU \(SettingsView.version)" }
            if state == "unknown", let error, !error.isEmpty { return error }
            return detail
        }
    }

    static func run(force: Bool) async -> State {
        let result = await CLI.run(force ? ["update", "--json", "--force"] : ["update", "--json"])
        if var state = try? AIUJSON.decoder().decode(State.self, from: result.stdout) {
            if state.error == nil && result.status != 0 { state.error = result.message }
            return state
        }
        return State(state: "unknown",
                     detail: result.message.isEmpty ? "could not check for updates" : result.message)
    }
}

@MainActor
enum AppPreference {
    static var launchesAtLogin: Bool { SMAppService.mainApp.status == .enabled }

    /// Asks macOS once per flip. A refusal puts the toggle back and keeps the error,
    /// without the second register or unregister an `onChange` revert would trigger.
    static func launchAtLogin(_ isOn: Binding<Bool>, error: Binding<String?>) -> Binding<Bool> {
        Binding {
            isOn.wrappedValue
        } set: { on in
            do {
                if on { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
                isOn.wrappedValue = on
                error.wrappedValue = nil
            } catch let failure {
                error.wrappedValue = failure.localizedDescription
                isOn.wrappedValue = launchesAtLogin
            }
        }
    }

    static func showDockIcon(_ show: Bool) {
        NSApp.setActivationPolicy(show ? .regular : .accessory)
        if show { NSApp.activate() }
    }
}

struct SettingsView: View {
    static let trademarkNotice = "Claude is a trademark of Anthropic, PBC. OpenAI and Codex are trademarks of OpenAI. AIU is not affiliated with or endorsed by either; their logos only label whose usage is shown."
    static let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "dev"

    @Environment(Store.self) private var store
    @AppStorage("showDockIcon") private var showDockIcon = false
    @State private var launchAtLogin = AppPreference.launchesAtLogin
    @State private var launchError: String?
    @State private var link = CLILink.State()
    @State private var copiedCommand = false

    /// Install or remove the `aiu` command without leaving the panel.
    @ViewBuilder
    private var terminalCommand: some View {
        HStack(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: 2) {
                Text("Terminal command")
                Text(link.detail.isEmpty ? "Adds ~/.local/bin/aiu for the terminal" : link.detail)
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
                    .wrapsVertically()
            }
            Spacer(minLength: 8)
            if link.isInstalled {
                Button("Remove") { Task { link = await CLILink.run("remove") } }.buttonStyle(.glass)
            } else if link.canInstall {
                Button("Install") { Task { link = await CLILink.run("install") } }.buttonStyle(.glass)
            }
        }
        if let error = link.error {
            Text(error).font(.caption).foregroundStyle(.secondary).wrapsVertically()
        }
        if link.isInstalled && !link.onPath {
            Text("~/.local/bin is not on your PATH — add it in your shell profile.")
                .font(.caption2)
                .foregroundStyle(.secondary)
                .wrapsVertically()
        }
    }

    /// Reopens the onboarding window, which rechecks every item on appearing.
    @ViewBuilder
    private var keychainAccess: some View {
        HStack(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: 2) {
                Text("Keychain access")
                Text(store.needsKeychainApproval ? "macOS will ask before AIU can read a login" : "Check which logins macOS would ask about")
                    .font(.caption2)
                    .foregroundStyle(store.needsKeychainApproval ? AnyShapeStyle(Palette.accent) : AnyShapeStyle(.tertiary))
                    .wrapsVertically()
            }
            Spacer(minLength: 8)
            Button("Review") { OnboardingWindow.show(store) }.buttonStyle(.glass)
        }
    }

    /// Whether a newer release exists, and the command that installs it. aiu never
    /// replaces itself — a Homebrew install belongs to Homebrew, and a build from a
    /// clone belongs to the clone — so this reports and hands over the command.
    @ViewBuilder
    private var updates: some View {
        HStack(alignment: .firstTextBaseline) {
            VStack(alignment: .leading, spacing: 2) {
                Toggle("Check for updates automatically", isOn: Binding(
                    get: { store.autoCheckUpdates },
                    set: { store.autoCheckUpdates = $0 }
                ))
                Text(updateSummary)
                    .font(.caption2)
                    .foregroundStyle(store.update.isAvailable ? AnyShapeStyle(Palette.accent) : AnyShapeStyle(.tertiary))
                    .wrapsVertically()
            }
            Spacer(minLength: 8)
            Button(store.checkingUpdate ? "Checking…" : "Check Now") {
                Task { await store.checkForUpdates(force: true) }
            }
            .buttonStyle(.glass)
            .disabled(store.checkingUpdate)
        }

        if store.update.isAvailable, let command = store.update.command, !command.isEmpty {
            HStack(spacing: 6) {
                Text(command)
                    .font(.system(.caption2, design: .monospaced))
                    .textSelection(.enabled)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .padding(.horizontal, 7)
                    .padding(.vertical, 4)
                    .background(.primary.opacity(0.07), in: .rect(cornerRadius: 6))
                Button {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(command, forType: .string)
                    copiedCommand = true
                    Task { try? await Task.sleep(for: .seconds(2)); copiedCommand = false }
                } label: {
                    Image(systemName: copiedCommand ? "checkmark" : "document.on.document")
                }
                .buttonStyle(.glass)
                .controlSize(.small)
                .help("Copy the command")
                Spacer(minLength: 0)
                if let raw = store.update.url, let link = URL(string: raw) {
                    Link("Release notes", destination: link).font(.caption2)
                }
            }
        }
    }

    private var updateSummary: String { store.update.summary }

    var body: some View {
        @Bindable var store = store
        VStack(alignment: .leading, spacing: 12) {
            Picker("Refresh every", selection: $store.refreshMinutes) {
                ForEach([5, 10, 15, 30], id: \.self) { Text("\($0) min").tag($0) }
            }
            Toggle("Launch at login", isOn: AppPreference.launchAtLogin($launchAtLogin, error: $launchError))
            Toggle("Show Dock icon", isOn: $showDockIcon)
                .onChange(of: showDockIcon) { _, show in AppPreference.showDockIcon(show) }
            if let launchError {
                Text(launchError).font(.caption).foregroundStyle(.secondary)
            }
            Divider().opacity(0.4)
            terminalCommand
            Text("aiu reads each account at most once every 5 minutes, shared with the terminal.")
                .font(.caption2)
                .foregroundStyle(.tertiary)
                .wrapsVertically()
            Divider().opacity(0.4)
            keychainAccess
            Divider().opacity(0.4)
            updates
            Divider().opacity(0.4)
            Text(Self.trademarkNotice)
                .font(.caption2)
                .foregroundStyle(.tertiary)
                .wrapsVertically()
            HStack {
                Text("AIU \(Self.version)")
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
                Spacer()
                Button("Quit AIU") { NSApp.terminate(nil) }
                    .buttonStyle(.glass)
            }
        }
        .padding(14)
        .cardSurface()
        .task {
            link = await CLILink.run("status")
            // Cached, so opening Settings repeatedly costs nothing.
            if store.update.isUnchecked { await store.checkForUpdates() }
        }
    }
}

enum Pane { case usage, add, settings }

struct Panel: View {
    /// The list grows with its content up to this, then scrolls.
    private static let maxListHeight: CGFloat = 520

    @Environment(Store.self) private var store
    @State private var pane: Pane = .usage
    @State private var listHeight: CGFloat = 0
    @State private var listPosition = ScrollPosition(edge: .top)
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            GlassEffectContainer(spacing: 8) {
                header
            }
            if let error = store.lastError {
                Label(error, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(4)
                    .padding(.horizontal, 4)
            }
            switch pane {
            case .usage: usage
            case .add: AddAccountView { pane = .usage }
            case .settings: SettingsView()
            }
            footer
        }
        .padding(12)
        .frame(width: 360)
        .onAppear {
            // The panel reopens where it was left; the summary belongs on screen.
            pane = store.loginProvider == nil ? .usage : .add
            listPosition.scrollTo(edge: .top)
            store.refreshIfStale()
        }
        .animation(.smooth(duration: 0.25), value: pane)
        .onChange(of: store.loginProvider) { _, pending in
            if pending != nil { pane = .add }
            else if pane == .add { pane = .usage }
        }
    }

    private var header: some View {
        HStack(spacing: 8) {
            Text(pane == .add ? (store.loginAccount == nil ? "Add Account" : "Relink Account") : pane == .settings ? "Settings" : "Usage")
                .font(.title3.weight(.semibold))
            Spacer()
            if pane == .usage {
                iconButton("arrow.clockwise", help: "Refresh") { Task { await store.refresh() } }
                    .disabled(store.loading)
                iconButton("macwindow", help: "Open dashboard") {
                    openWindow(id: DashboardView.windowID)
                    NSApp.activate()
                }
                iconButton("plus", help: "Add account") { pane = .add }
                iconButton("gearshape", help: "Settings") { pane = .settings }
            } else {
                iconButton("xmark", help: "Back") {
                    if pane == .add { store.cancelLogin() }
                    pane = .usage
                }
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .cardSurface(cornerRadius: 18)
    }

    @ViewBuilder
    private var usage: some View {
        if store.accounts.isEmpty && store.updatedAt != nil {
            VStack(spacing: 10) {
                Image(systemName: "person.crop.circle.badge.plus").font(.largeTitle).foregroundStyle(.secondary)
                Text("No accounts tracked yet").font(.headline)
                Button("Add Account") { pane = .add }.buttonStyle(.glass)
            }
            .frame(maxWidth: .infinity)
            .padding(24)
            .cardSurface()
        } else if store.accounts.isEmpty {
            ProgressView().frame(maxWidth: .infinity).padding(24)
        } else {
            ScrollView {
                GlassEffectContainer(spacing: 8) {
                    VStack(alignment: .leading, spacing: 14) {
                        SummaryCard()
                        ForEach(Provider.allCases) { ProviderSection(provider: $0) }
                    }
                    // Keep the cards clear of the indicator instead of under it.
                    .padding(.trailing, 9)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { listHeight = $0 }
                }
            }
            .scrollPosition($listPosition)
            .scrollBounceBehavior(.basedOnSize)
            .scrollIndicators(.hidden)
            .slimScrollIndicator()
            // The measured height, capped: a ScrollView has no natural height of its
            // own, and fixedSize would let it grow past the panel and paint over the
            // pinned header instead of scrolling under it.
            .frame(height: min(max(listHeight, 80), Self.maxListHeight))
            .clipShape(.rect(cornerRadius: 18))
        }
    }

    private var footer: some View {
        HStack {
            if let notice = store.notice {
                Label(notice, systemImage: "checkmark").lineLimit(1)
            } else if store.loading {
                Text("Refreshing…")
            } else if let updatedAt = store.updatedAt {
                Text("Updated \(updatedAt.formatted(date: .omitted, time: .shortened))")
            }
            Spacer()
        }
        .font(.caption2)
        .foregroundStyle(.tertiary)
        .padding(.horizontal, 6)
    }

    private func iconButton(_ symbol: String, help: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Image(systemName: symbol)
                .font(.system(size: 12, weight: .semibold))
                .frame(width: 24, height: 24)
        }
        .buttonStyle(.glass)
        .buttonBorderShape(.circle)
        .help(help)
    }
}

extension View {
    /// The panel's card surface. Deliberately not `.glassEffect`: stacked glass reads
    /// as murky over a busy desktop, and its backdrop layer ignores a scroll view's
    /// clip, so cards drew over the pinned header.
    func cardSurface(cornerRadius: CGFloat = 16, active: Bool = false) -> some View {
        // The tint goes on top of the material, not behind it: a second `.background`
        // would sit under the opaque material and never show.
        background {
            ZStack {
                Rectangle().fill(.thickMaterial)
                Palette.accent.opacity(active ? 0.13 : 0)
            }
            .clipShape(.rect(cornerRadius: cornerRadius))
        }
        .overlay(
            RoundedRectangle(cornerRadius: cornerRadius)
                .strokeBorder(active ? Palette.accent.opacity(0.30) : .primary.opacity(0.07), lineWidth: 1)
        )
    }

    /// Let wrapped text size itself vertically inside the fixed-width panel.
    func wrapsVertically() -> some View { fixedSize(horizontal: false, vertical: true) }

    /// A thin indicator drawn over the scroll view's trailing edge. The system one is
    /// wider and sits under the glass cards; this one stays in front of them.
    func slimScrollIndicator() -> some View { modifier(SlimScrollIndicator()) }
}

private struct ScrollMetrics: Equatable {
    var offset: CGFloat = 0
    var visible: CGFloat = 0
    var content: CGFloat = 0

    var scrollable: CGFloat { max(0, content - visible) }
    var thumbHeight: CGFloat { max(28, visible * (visible / max(content, 1))) }
    var thumbOffset: CGFloat {
        guard scrollable > 0 else { return 0 }
        let travel = visible - thumbHeight
        return min(max(offset / scrollable, 0), 1) * travel
    }
}

private struct SlimScrollIndicator: ViewModifier {
    @State private var metrics = ScrollMetrics()

    func body(content: Content) -> some View {
        content
            .onScrollGeometryChange(for: ScrollMetrics.self) { geometry in
                ScrollMetrics(
                    offset: geometry.contentOffset.y,
                    visible: geometry.containerSize.height,
                    content: geometry.contentSize.height
                )
            } action: { _, new in
                metrics = new
            }
            .overlay(alignment: .topTrailing) {
                if metrics.scrollable > 1 {
                    Capsule()
                        .fill(.primary.opacity(0.28))
                        .frame(width: 3, height: metrics.thumbHeight)
                        .offset(y: metrics.thumbOffset)
                        .padding(.trailing, 1)
                        .allowsHitTesting(false)
                        .transition(.opacity)
                }
            }
    }
}

// MARK: - App

final class AIUAppDelegate: NSObject, NSApplicationDelegate {
    func applicationWillFinishLaunching(_ notification: Notification) {
        let showDockIcon = UserDefaults.standard.bool(forKey: "showDockIcon")
        NSApp.setActivationPolicy(showDockIcon ? .regular : .accessory)
    }
}

@main
struct AIUBarApp: App {
    @NSApplicationDelegateAdaptor(AIUAppDelegate.self) private var appDelegate
    @State private var store = Store()

    var body: some Scene {
        Window("AIU", id: DashboardView.windowID) {
            DashboardView()
                .environment(store)
                .frame(minWidth: 860, minHeight: 520)
        }
        .defaultSize(width: 1180, height: 820)
        .windowToolbarStyle(.unified)

        MenuBarExtra {
            Panel().environment(store)
        } label: {
            Image(nsImage: store.barImage)
                .accessibilityLabel("aiu usage")
        }
        .menuBarExtraStyle(.window)
    }
}
