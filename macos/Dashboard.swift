import AppKit
import SwiftUI

extension Provider {
    var tint: Color {
        switch self {
        case .claude: Color(red: 0.85, green: 0.47, blue: 0.34)
        case .codex: Color(red: 0.18, green: 0.72, blue: 0.65)
        case .antigravity: Color(red: 0.40, green: 0.58, blue: 0.96)
        }
    }
}

enum Pace {
    case ahead, on, under

    var label: String {
        switch self {
        case .ahead: "Ahead of pace"
        case .on: "On pace"
        case .under: "Under pace"
        }
    }

    var color: Color {
        switch self {
        case .ahead: .orange
        case .on: .secondary
        case .under: .green
        }
    }
}

extension UsageWindow {
    var isKnown: Bool { known ?? true }
    var left: Double { min(100, max(0, 100 - percent)) }
    var isSpent: Bool { isKnown && left <= 0 }

    func timeLeftShare(at now: Date) -> Double? {
        guard let resetsAt, let openedAt else { return nil }
        let total = resetsAt.timeIntervalSince(openedAt)
        guard total > 0 else { return nil }
        return min(1, max(0, resetsAt.timeIntervalSince(now) / total))
    }

    func pace(at now: Date) -> Pace? {
        guard isKnown, let share = timeLeftShare(at: now) else { return nil }
        let gap = left - share * 100
        if gap < -5 { return .ahead }
        if gap > 5 { return .under }
        return .on
    }

    func runsOut(at now: Date) -> Date? {
        guard isKnown, percent > 0, percent < 100, let resetsAt, let openedAt else { return nil }
        let elapsed = now.timeIntervalSince(openedAt)
        guard elapsed > 0 else { return nil }
        let end = openedAt.addingTimeInterval(elapsed * 100 / percent)
        return end < resetsAt ? end : nil
    }

    func burnPoints(at now: Date) -> [CGPoint] {
        guard isKnown, let resetsAt, let openedAt else { return [] }
        let total = resetsAt.timeIntervalSince(openedAt)
        guard total > 0 else { return [] }
        var points = [CGPoint(x: 0, y: 100)]
        for sample in history ?? [] where sample.at > openedAt && sample.at < now {
            points.append(CGPoint(x: sample.at.timeIntervalSince(openedAt) / total, y: min(100, max(0, 100 - sample.percent))))
        }
        points.append(CGPoint(x: min(1, max(0, now.timeIntervalSince(openedAt) / total)), y: left))
        return points
    }
}

extension Account {
    var shownWindows: [UsageWindow] {
        windows.filter { !$0.key.lowercased().contains("3p") && !$0.label.lowercased().hasSuffix(" 3p") }
    }

    var bankedCount: Int { bankedResets?.availableCount ?? 0 }
}

struct BurnChart: View {
    let window: UsageWindow
    let color: Color
    let now: Date
    var lineWidth: CGFloat = 1.5
    var filled = false

    var body: some View {
        Canvas { context, size in
            let inset = lineWidth + 1.5
            let width = size.width - inset * 2, height = size.height - inset * 2
            func place(_ point: CGPoint) -> CGPoint {
                CGPoint(x: inset + point.x * width, y: inset + (1 - point.y / 100) * height)
            }
            var pace = Path()
            pace.move(to: place(CGPoint(x: 0, y: 100)))
            pace.addLine(to: place(CGPoint(x: 1, y: 0)))
            context.stroke(pace, with: .color(.secondary.opacity(0.55)), style: StrokeStyle(lineWidth: 1, dash: [3, 3]))

            let points = window.burnPoints(at: now).map(place)
            guard let last = points.last else { return }
            var line = Path()
            line.addLines(points)
            if filled, let first = points.first {
                var area = line
                area.addLine(to: CGPoint(x: last.x, y: inset + height))
                area.addLine(to: CGPoint(x: first.x, y: inset + height))
                area.closeSubpath()
                context.fill(area, with: .color(color.opacity(0.16)))
            }
            context.stroke(line, with: .color(color), style: StrokeStyle(lineWidth: lineWidth, lineCap: .round, lineJoin: .round))
            let radius = lineWidth + 1
            context.fill(Path(ellipseIn: CGRect(x: last.x - radius, y: last.y - radius, width: radius * 2, height: radius * 2)), with: .color(color))
        }
        .accessibilityHidden(true)
    }
}

struct LimitBar: View {
    let window: UsageWindow
    let color: Color
    let now: Date

    var body: some View {
        GeometryReader { geometry in
            ZStack(alignment: .leading) {
                Capsule().fill(Color.primary.opacity(0.14)).frame(height: 6)
                if window.isKnown, window.left > 0 {
                    Capsule().fill(color).frame(width: max(4, geometry.size.width * window.left / 100), height: 6)
                }
                if let share = window.timeLeftShare(at: now) {
                    RoundedRectangle(cornerRadius: 1)
                        .fill(Color.primary)
                        .frame(width: 2, height: 12)
                        .offset(x: min(geometry.size.width - 2, max(0, geometry.size.width * share - 1)))
                }
            }
            .frame(height: 12)
        }
        .frame(height: 12)
    }
}

struct LimitLine: View {
    let window: UsageWindow
    let provider: Provider
    let now: Date

    private var color: Color { window.isSpent ? .red : provider.tint }

    var body: some View {
        HStack(spacing: 8) {
            Text(window.label)
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .frame(width: 66, alignment: .leading)
            BurnChart(window: window, color: color, now: now)
                .frame(width: 48, height: 16)
            LimitBar(window: window, color: color, now: now)
                .frame(maxWidth: .infinity)
            Text(window.isKnown ? "\(Int(window.left.rounded()))%" : "–")
                .font(.caption.weight(.semibold))
                .monospacedDigit()
                .foregroundStyle(window.isSpent ? Color.red : Color.primary)
                .frame(width: 38, alignment: .trailing)
            Text(window.resetsAt.map { compactInterval(until: $0, from: now) } ?? "idle")
                .font(.caption2)
                .monospacedDigit()
                .foregroundStyle(.secondary)
                .frame(width: 50, alignment: .trailing)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(summary)
        .help(summary)
    }

    private var summary: String {
        var parts = [window.isKnown ? "\(window.label): \(Int(window.left.rounded()))% left" : "\(window.label): unknown"]
        if let share = window.timeLeftShare(at: now) { parts.append("\(Int((share * 100).rounded()))% of the window left") }
        if let resetsAt = window.resetsAt { parts.append("resets \(resetsAt.formatted(date: .abbreviated, time: .shortened))") }
        return parts.joined(separator: ", ")
    }
}

struct DashboardAccountRow: View {
    let account: Account
    let selected: Bool
    let now: Date

    var body: some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack(spacing: 8) {
                Circle()
                    .fill(account.active ? Color.green : Color.primary.opacity(0.22))
                    .frame(width: 8, height: 8)
                Text(account.label)
                    .font(.system(.body, weight: .semibold))
                    .lineLimit(1)
                if account.active {
                    Text("in use").font(.caption).foregroundStyle(.green)
                }
                if account.recommended == true {
                    Text("use next").font(.caption).foregroundStyle(.secondary)
                }
                Spacer(minLength: 4)
                if account.bankedCount > 0 {
                    HStack(spacing: 3) {
                        ForEach(0..<min(account.bankedCount, 5), id: \.self) { _ in
                            RoundedRectangle(cornerRadius: 2).fill(account.kind.tint).frame(width: 7, height: 7)
                        }
                        Text("\(account.bankedCount) banked")
                    }
                    .font(.caption.weight(.medium))
                    .foregroundStyle(account.kind.tint)
                }
                if account.stale != nil || account.error != nil || account.login.state != "ok" {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.caption)
                        .foregroundStyle(.orange)
                        .help(account.error ?? account.stale ?? account.login.message)
                }
            }
            if let error = account.error {
                Text(error).font(.caption).foregroundStyle(.secondary).lineLimit(2).padding(.leading, 16)
            } else {
                VStack(spacing: 4) {
                    ForEach(account.shownWindows, id: \.key) { LimitLine(window: $0, provider: account.kind, now: now) }
                }
                .padding(.leading, 16)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 9)
        .background(selected ? Color.accentColor.opacity(0.18) : Color.clear, in: .rect(cornerRadius: 8))
        .overlay {
            if selected { RoundedRectangle(cornerRadius: 8).strokeBorder(Color.accentColor.opacity(0.45), lineWidth: 1) }
        }
        .contentShape(.rect)
    }
}

struct DashboardAccountList: View {
    @Environment(Store.self) private var store
    @Binding var selection: String?

    var body: some View {
        TimelineView(.everyMinute) { context in
            list(now: context.date)
        }
    }

    private func list(now: Date) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 2) {
                ForEach(Provider.allCases) { provider in
                    let accounts = store.group(provider)
                    if !accounts.isEmpty {
                        HStack(spacing: 8) {
                            RoundedRectangle(cornerRadius: 2).fill(provider.tint).frame(width: 8, height: 8)
                            Text(provider.name).font(.caption.weight(.semibold))
                            Spacer()
                            if let pick = store.recommended(provider) {
                                Text("use next: \(pick.label)").font(.caption).foregroundStyle(.secondary)
                            } else if !provider.supportsSwitch {
                                Text("read only").font(.caption).foregroundStyle(.secondary)
                            }
                        }
                        .padding(.horizontal, 12)
                        .padding(.top, 10)
                        .padding(.bottom, 2)
                        ForEach(accounts) { account in
                            Button {
                                selection = account.id
                            } label: {
                                DashboardAccountRow(account: account, selected: selection == account.id, now: now)
                            }
                            .buttonStyle(.plain)
                            .accessibilityAddTraits(selection == account.id ? .isSelected : [])
                        }
                    }
                }
            }
            .padding(8)
        }
    }
}

struct DashboardWindowCard: View {
    let window: UsageWindow
    let provider: Provider
    let now: Date

    private var color: Color { window.isSpent ? .red : provider.tint }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline) {
                Text(window.label).font(.headline)
                Spacer()
                Text(window.isKnown ? "\(Int(window.left.rounded()))% left" : "unknown")
                    .font(.headline)
                    .monospacedDigit()
                    .foregroundStyle(window.isSpent ? Color.red : Color.primary)
            }
            if window.openedAt != nil {
                BurnChart(window: window, color: color, now: now, lineWidth: 2, filled: true)
                    .frame(height: 96)
                HStack {
                    if let openedAt = window.openedAt {
                        Text("opened \(openedAt.formatted(date: .abbreviated, time: .shortened))")
                    }
                    Spacer()
                    if let resetsAt = window.resetsAt {
                        Text("resets \(resetsAt.formatted(date: .abbreviated, time: .shortened))")
                    }
                }
                .font(.caption2)
                .foregroundStyle(.secondary)
            }
            LimitBar(window: window, color: color, now: now)
            Text(note)
                .font(.caption)
                .foregroundStyle(noteColor)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(14)
        .background(Color.primary.opacity(0.05), in: .rect(cornerRadius: 10))
        .overlay { RoundedRectangle(cornerRadius: 10).strokeBorder(Color.primary.opacity(0.08), lineWidth: 1) }
    }

    private var noteColor: Color {
        if window.isSpent { return .red }
        return window.pace(at: now)?.color ?? .secondary
    }

    private var note: String {
        guard window.isKnown else { return "The provider did not report a percentage for this limit." }
        guard let resetsAt = window.resetsAt else { return "Idle. Nothing spent in this window yet." }
        let reset = "Resets in \(compactInterval(until: resetsAt, from: now))."
        if window.isSpent { return "Limit reached. \(reset)" }
        guard let pace = window.pace(at: now) else { return reset }
        if let end = window.runsOut(at: now) {
            return "\(pace.label). At this rate it runs out in about \(compactInterval(until: end, from: now)), \(compactInterval(until: resetsAt, from: end)) before the reset."
        }
        return "\(pace.label). \(reset)"
    }
}

struct DashboardAccountDetail: View {
    @Environment(Store.self) private var store
    let account: Account
    let now: Date

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                HStack(alignment: .top, spacing: 12) {
                    VStack(alignment: .leading, spacing: 3) {
                        HStack(spacing: 8) {
                            RoundedRectangle(cornerRadius: 3).fill(account.kind.tint).frame(width: 10, height: 10)
                            Text(account.label).font(.title2.weight(.semibold))
                        }
                        Text([account.email, account.tier].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "))
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                        Text(account.active ? "In use by \(account.kind.client) · \(account.login.message)" : account.login.message)
                            .font(.callout)
                            .foregroundStyle(account.active ? Color.green : Color.secondary)
                    }
                    Spacer()
                    if account.canSwitch && !account.active {
                        Button("Switch to \(account.label)") { Task { await store.switchTo(account) } }
                            .disabled(store.switching)
                    }
                }
                if let why = account.why, account.recommended == true {
                    Label("Use next: \(why)", systemImage: "arrow.right.circle")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
                if let error = account.error {
                    Label(error, systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange)
                }
                if let stale = account.stale {
                    Label(stale.capitalizedFirst, systemImage: "clock.arrow.circlepath").font(.callout).foregroundStyle(.orange)
                }
                ForEach(account.shownWindows, id: \.key) { DashboardWindowCard(window: $0, provider: account.kind, now: now) }
                if let resets = account.bankedResets {
                    BankedResetControls(account: account, resets: resets)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(14)
                        .background(Color.primary.opacity(0.05), in: .rect(cornerRadius: 10))
                        .overlay { RoundedRectangle(cornerRadius: 10).strokeBorder(Color.primary.opacity(0.08), lineWidth: 1) }
                }
                HStack {
                    if account.kind.supportsLogin {
                        Button("Relink with Browser…", systemImage: "globe") {
                            store.beginLogin(account.kind, label: "", account: account)
                        }
                        .disabled(store.loginProvider != nil)
                    }
                    Spacer()
                    Button("Remove…", role: .destructive) { Task { await store.remove(account) } }
                }
            }
            .padding(20)
            .frame(maxWidth: 720, alignment: .leading)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .task(id: account.id) {
            if account.bankedResets != nil { await store.loadResetDetails(account) }
        }
    }
}

struct DashboardDetailPane: View {
    @Environment(Store.self) private var store
    @Binding var selection: String?

    var body: some View {
        if let account = store.accounts.first(where: { $0.id == selection }) {
            TimelineView(.everyMinute) { context in
                DashboardAccountDetail(account: account, now: context.date)
            }
        } else {
            Text("Select an account")
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}

private extension View {
    func statusBanner() -> some View {
        font(.callout)
            .lineLimit(3)
            .textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 16)
            .padding(.vertical, 8)
            .background(.bar)
    }
}

enum DashboardSection: String, Hashable {
    case dashboard, settings
}

struct DashboardView: View {
    static let windowID = "dashboard"

    @Environment(Store.self) private var store
    @State private var section: DashboardSection? = .dashboard
    @State private var selection: String?
    @State private var adding = false

    var body: some View {
        NavigationSplitView {
            List(selection: $section) {
                Label("Dashboard", systemImage: "chart.bar.xaxis").tag(DashboardSection.dashboard)
                Label("Settings", systemImage: "slider.horizontal.3").tag(DashboardSection.settings)
            }
            .navigationSplitViewColumnWidth(min: 160, ideal: 180, max: 240)
            .safeAreaInset(edge: .bottom) { summary }
        } detail: {
            if section == .settings {
                ScrollView {
                    SettingsView()
                        .frame(maxWidth: 520)
                        .padding(20)
                        .frame(maxWidth: .infinity, alignment: .topLeading)
                }
            } else {
                dashboard
            }
        }
        .safeAreaInset(edge: .top, spacing: 0) { status }
        .navigationTitle("AIU")
        .navigationSubtitle(subtitle)
        .toolbar {
            ToolbarItemGroup {
                Button("Refresh", systemImage: "arrow.clockwise") { Task { await store.refresh() } }
                    .disabled(store.loading)
                Button("Add Account", systemImage: "plus") { adding = true }
            }
        }
        .sheet(isPresented: $adding) {
            VStack(alignment: .trailing, spacing: 12) {
                AddAccountView { adding = false }
                Button("Close") {
                    store.cancelLogin()
                    adding = false
                }
            }
            .environment(store)
            .padding(20)
            .frame(width: 400)
        }
        .onAppear {
            store.refreshIfStale()
            pickDefault()
            if store.loginProvider != nil { adding = true }
        }
        .onChange(of: store.loginProvider) { _, pending in
            adding = pending != nil
        }
        .onChange(of: store.accounts) { _, _ in pickDefault() }
    }

    @ViewBuilder
    private var dashboard: some View {
        if store.accounts.isEmpty {
            VStack(spacing: 10) {
                if store.updatedAt == nil && store.lastError == nil {
                    ProgressView()
                } else {
                    Text(store.lastError ?? "No accounts tracked yet").font(.headline).multilineTextAlignment(.center)
                    Button("Add Account") { adding = true }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .padding(24)
        } else {
            HSplitView {
                DashboardAccountList(selection: $selection)
                    .frame(minWidth: 340, idealWidth: 400, maxWidth: 560, maxHeight: .infinity)
                DashboardDetailPane(selection: $selection)
                    .frame(minWidth: 360, maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    @ViewBuilder
    private var status: some View {
        if let error = store.lastError, !store.accounts.isEmpty {
            Label(error, systemImage: "exclamationmark.triangle.fill")
                .foregroundStyle(.orange)
                .statusBanner()
        } else if let notice = store.notice {
            Label(notice, systemImage: "checkmark.circle.fill")
                .foregroundStyle(.secondary)
                .statusBanner()
        }
    }

    private var subtitle: String {
        var parts = ["\(store.accounts.count) account\(store.accounts.count == 1 ? "" : "s")"]
        if store.loading {
            parts.append("refreshing")
        } else if let updatedAt = store.updatedAt {
            parts.append("updated \(updatedAt.formatted(date: .omitted, time: .shortened))")
        }
        return parts.joined(separator: " · ")
    }

    private var summary: some View {
        let banked = store.accounts.reduce(0) { $0 + $1.bankedCount }
        return VStack(alignment: .leading, spacing: 6) {
            let picks = Provider.allCases.compactMap { provider in store.recommended(provider).map { (provider, $0) } }
            if !picks.isEmpty {
                Text("Use next").foregroundStyle(.secondary)
                ForEach(picks, id: \.1.id) { provider, account in
                    HStack(spacing: 7) {
                        RoundedRectangle(cornerRadius: 2).fill(provider.tint).frame(width: 8, height: 8)
                        Text("\(provider.name) · \(account.label)").lineLimit(1)
                    }
                }
            }
            if banked > 0 {
                Text("\(banked) banked reset\(banked == 1 ? "" : "s") ready").foregroundStyle(.secondary)
            }
        }
        .font(.caption)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 18)
        .padding(.vertical, 14)
    }

    private func pickDefault() {
        if let selection, store.accounts.contains(where: { $0.id == selection }) { return }
        selection = (store.accounts.first(where: \.active) ?? store.accounts.first)?.id
    }
}
