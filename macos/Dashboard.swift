import AppKit
import SwiftUI

// MARK: - Model helpers

extension Provider {
    var brand: Color {
        switch self {
        case .claude: Color(red: 0.85, green: 0.47, blue: 0.34)
        case .codex: DashPalette.adaptive(dark: NSColor(white: 0.62, alpha: 1), light: NSColor(white: 0.42, alpha: 1))
        case .antigravity: Color(red: 0.31, green: 0.53, blue: 0.97)
        }
    }

    /// OpenAI's mark is black or white, so only the others are coloured.
    var logoColor: Color { self == .codex ? .primary : brand }
}

enum DashPalette {
    static let good = adaptive(dark: NSColor(red: 0.30, green: 0.80, blue: 0.42, alpha: 1),
                               light: NSColor(red: 0.10, green: 0.50, blue: 0.22, alpha: 1))
    static let warn = adaptive(dark: NSColor(red: 0.98, green: 0.64, blue: 0.27, alpha: 1),
                               light: NSColor(red: 0.70, green: 0.38, blue: 0.04, alpha: 1))
    static let spent = adaptive(dark: NSColor(red: 0.89, green: 0.38, blue: 0.30, alpha: 1),
                                light: NSColor(red: 0.77, green: 0.29, blue: 0.21, alpha: 1))

    static let page = adaptive(dark: NSColor(white: 0.115, alpha: 1), light: NSColor(white: 0.965, alpha: 1))
    static let card = adaptive(dark: NSColor(white: 0.145, alpha: 1), light: .white)
    static let border = adaptive(dark: NSColor(white: 1, alpha: 0.1), light: NSColor(white: 0, alpha: 0.08))
    static let track = adaptive(dark: NSColor(white: 1, alpha: 0.1), light: NSColor(white: 0, alpha: 0.08))

    static func adaptive(dark: NSColor, light: NSColor) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light
        })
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
        case .ahead: DashPalette.warn
        case .on: .secondary
        case .under: DashPalette.good
        }
    }

    var symbol: String {
        switch self {
        case .ahead: "hare.fill"
        case .on: "equal.circle.fill"
        case .under: "tortoise.fill"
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

    /// How fast the window is being spent against an even pace: 1 spends it exactly by
    /// the reset, 2 spends it in half the time. Nil until enough of the window has passed
    /// for the ratio to mean anything.
    func burnRate(at now: Date) -> Double? {
        guard isKnown, let share = timeLeftShare(at: now) else { return nil }
        let elapsed = 1 - share
        guard elapsed >= 0.02 else { return nil }
        return percent / (elapsed * 100)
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

    func note(at now: Date, absolute: Bool = false) -> String {
        guard isKnown else { return "The provider did not report a percentage for this limit." }
        guard let resetsAt else { return "Idle. Nothing spent in this window yet." }
        let reset = absolute
            ? "Resets \(compactAbsoluteDate(resetsAt, now: now))."
            : "Resets in \(compactInterval(until: resetsAt, from: now))."
        if isSpent { return "Limit reached. \(reset)" }
        guard let pace = pace(at: now) else { return reset }
        if let end = runsOut(at: now) {
            if absolute {
                return "\(pace.label). At this rate it runs out around \(compactAbsoluteDate(end, now: now)), before the \(compactAbsoluteDate(resetsAt, now: now)) reset."
            }
            return "\(pace.label). At this rate it runs out in about \(compactInterval(until: end, from: now)), \(compactInterval(until: resetsAt, from: end)) before the reset."
        }
        return "\(pace.label). \(reset)"
    }

    func noteColor(at now: Date) -> Color {
        if isSpent { return DashPalette.spent }
        return pace(at: now)?.color ?? .secondary
    }

    var leftText: String { isKnown ? "\(Int(left.rounded()))%" : "–" }

    func spokenSummary(at now: Date) -> String {
        var parts = [isKnown ? "\(label): \(Int(left.rounded()))% left" : "\(label): unknown"]
        if let resetsAt { parts.append("resets in \(compactInterval(until: resetsAt, from: now))") }
        return parts.joined(separator: ", ")
    }
}

extension Account {
    var shownWindows: [UsageWindow] {
        windows.filter { !$0.key.lowercased().contains("3p") && !$0.label.lowercased().hasSuffix(" 3p") }
    }

    var bankedCount: Int { bankedResets?.availableCount ?? 0 }

    /// The tightest known limit: the one the sidebar's percentage, the overview row and
    /// the account page all lead with, so the three never disagree.
    var primaryWindow: UsageWindow? {
        shownWindows.filter(\.isKnown).min { $0.left < $1.left } ?? shownWindows.first
    }

    var headroom: Double? {
        primaryWindow.flatMap { $0.isKnown ? $0.left : nil }
    }

    var warning: String? {
        if let error { return error }
        if needsLogin || login.state == "expiring" { return login.message }
        return stale
    }
}

// MARK: - Charts

struct BurnChart: View {
    let window: UsageWindow
    let color: Color
    let now: Date
    var lineWidth: CGFloat = 1.5
    var filled = false
    var grid = false

    var body: some View {
        Canvas { context, size in
            let inset = lineWidth + 1.5
            let width = size.width - inset * 2, height = size.height - inset * 2
            func place(_ point: CGPoint) -> CGPoint {
                CGPoint(x: inset + point.x * width, y: inset + (1 - point.y / 100) * height)
            }
            if grid {
                for level in [25.0, 50, 75] {
                    var line = Path()
                    line.move(to: place(CGPoint(x: 0, y: level)))
                    line.addLine(to: place(CGPoint(x: 1, y: level)))
                    context.stroke(line, with: .color(.primary.opacity(0.06)), lineWidth: 1)
                }
                if let share = window.timeLeftShare(at: now) {
                    var today = Path()
                    today.move(to: place(CGPoint(x: 1 - share, y: 100)))
                    today.addLine(to: place(CGPoint(x: 1 - share, y: 0)))
                    context.stroke(today, with: .color(.primary.opacity(0.12)), style: StrokeStyle(lineWidth: 1, dash: [2, 3]))
                }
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
                context.fill(area, with: .linearGradient(
                    Gradient(colors: [color.opacity(0.32), color.opacity(0.02)]),
                    startPoint: CGPoint(x: 0, y: inset), endPoint: CGPoint(x: 0, y: inset + height)))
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
    var thickness: CGFloat = 8

    var body: some View {
        GeometryReader { geometry in
            let width = geometry.size.width
            ZStack(alignment: .leading) {
                Hatch(color: color)
                    .clipShape(.capsule)
                    .frame(height: thickness)
                if window.isKnown, window.left > 0 {
                    Capsule().fill(color).frame(width: max(thickness, width * window.left / 100), height: thickness)
                }
                if let share = window.timeLeftShare(at: now) {
                    let x = min(width - 5.5, max(0, width * share - 2.75))
                    RoundedRectangle(cornerRadius: 2)
                        .frame(width: 5.5, height: thickness + 6)
                        .offset(x: x)
                        .blendMode(.destinationOut)
                    RoundedRectangle(cornerRadius: 1.5)
                        .fill(Color.primary)
                        .frame(width: 2.5, height: thickness + 6)
                        .offset(x: x + 1.5)
                }
            }
            .frame(height: thickness + 6)
            .compositingGroup()
        }
        .frame(height: thickness + 6)
        .animation(.smooth, value: window.left)
    }
}

struct Hatch: View {
    let color: Color

    var body: some View {
        Canvas { context, size in
            context.fill(Path(CGRect(origin: .zero, size: size)), with: .color(color.opacity(0.1)))
            var lines = Path()
            var x = -size.height
            while x < size.width {
                lines.move(to: CGPoint(x: x, y: size.height))
                lines.addLine(to: CGPoint(x: x + size.height, y: 0))
                x += 4
            }
            context.stroke(lines, with: .color(color.opacity(0.4)), lineWidth: 1)
        }
    }
}

struct PaceGauge: View {
    let window: UsageWindow
    let color: Color
    let now: Date

    private static let start = 160.0, sweep = 220.0

    var body: some View {
        Canvas { context, size in
            let lineWidth: CGFloat = 14
            let drop = sin(20 * CGFloat.pi / 180)
            let radius = min((size.width - lineWidth) / 2, (size.height - lineWidth - 18) / (1 + drop))
            let center = CGPoint(x: size.width / 2, y: lineWidth / 2 + radius)
            func point(_ share: Double, _ r: CGFloat = radius) -> CGPoint {
                let angle = CGFloat(Self.start + Self.sweep * share) * .pi / 180
                return CGPoint(x: center.x + r * cos(angle), y: center.y + r * sin(angle))
            }
            func arc(to share: Double) -> Path {
                var path = Path()
                let steps = max(2, Int(share * 96))
                path.move(to: point(0))
                for step in 1...steps { path.addLine(to: point(share * Double(step) / Double(steps))) }
                return path
            }
            let stroke = StrokeStyle(lineWidth: lineWidth, lineCap: .round)
            context.stroke(arc(to: 1), with: .color(DashPalette.track), style: stroke)
            let value = window.isKnown ? window.left / 100 : 0
            if value > 0.001 {
                context.stroke(arc(to: value), with: .color(color), style: stroke)
            }
            if let share = window.timeLeftShare(at: now) {
                var tick = Path()
                tick.move(to: point(share, radius - lineWidth / 2 - 3))
                tick.addLine(to: point(share, radius + lineWidth / 2 + 3))
                context.stroke(tick, with: .color(.primary.opacity(0.9)), style: StrokeStyle(lineWidth: 2.5, lineCap: .round))
                let label = point(share, radius - lineWidth - 26)
                context.draw(Text("even pace").font(.caption).foregroundStyle(.secondary), at: label)
            }
            if window.isKnown {
                let knob = point(value)
                context.fill(Path(ellipseIn: CGRect(x: knob.x - 7, y: knob.y - 7, width: 14, height: 14)), with: .color(color))
                context.fill(Path(ellipseIn: CGRect(x: knob.x - 3.5, y: knob.y - 3.5, width: 7, height: 7)), with: .color(DashPalette.card))
            }
            context.draw(Text("0%").font(.caption).foregroundStyle(.secondary), at: CGPoint(x: point(0).x, y: point(0).y + lineWidth + 6))
            context.draw(Text("100%").font(.caption).foregroundStyle(.secondary), at: CGPoint(x: point(1).x, y: point(1).y + lineWidth + 6))
        }
        .accessibilityElement()
        .accessibilityLabel("\(window.label): \(window.leftText) left")
    }
}

struct HeadroomRing: View {
    let left: Double?
    let color: Color

    var body: some View {
        ZStack {
            Circle().stroke(Color.primary.opacity(0.15), lineWidth: 2.5)
            Circle()
                .trim(from: 0, to: (left ?? 0) / 100)
                .stroke(color, style: StrokeStyle(lineWidth: 2.5, lineCap: .round))
                .rotationEffect(.degrees(-90))
        }
        .frame(width: 13, height: 13)
        .padding(1)
    }
}

// MARK: - Surfaces

struct DashCard<Content: View>: View {
    var padding: CGFloat = 20
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: 0) { content }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .padding(padding)
            .background(DashPalette.card, in: .rect(cornerRadius: 22, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: 22, style: .continuous)
                    .strokeBorder(DashPalette.border, lineWidth: 1)
            }
    }
}

struct Chip: View {
    let text: String
    var symbol: String?
    var color: Color = .secondary

    var body: some View {
        HStack(spacing: 4) {
            if let symbol { Image(systemName: symbol).imageScale(.small) }
            Text(text).lineLimit(1)
        }
        .font(.subheadline.weight(.semibold))
        .foregroundStyle(color)
        .padding(.horizontal, 10)
        .padding(.vertical, 4)
        .background(color.opacity(0.14), in: .capsule)
    }
}

struct Figure: View {
    let value: String
    let unit: String
    var color: Color = .primary

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 5) {
            Text(value)
                .font(.system(size: 42, weight: .semibold))
                .monospacedDigit()
                .foregroundStyle(color)
                .contentTransition(.numericText())
            Text(unit)
                .font(.title3.weight(.medium))
                .foregroundStyle(.secondary)
        }
        .lineLimit(1)
        .minimumScaleFactor(0.7)
    }
}

struct Banner<Trailing: View>: View {
    let text: String
    let symbol: String
    let color: Color
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: symbol)
            Text(text).lineLimit(3).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 8)
            trailing
        }
        .font(.callout.weight(.medium))
        .foregroundStyle(color)
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(color.opacity(0.13), in: .rect(cornerRadius: 12, style: .continuous))
    }
}

extension Banner where Trailing == EmptyView {
    init(text: String, symbol: String, color: Color) {
        self.init(text: text, symbol: symbol, color: color) { EmptyView() }
    }
}

/// Cards in rows of equal height, as many to a row as fit at `minWidth`.
struct CardGrid: View {
    struct Slot: Identifiable {
        let id: String
        let view: AnyView
        init(_ id: String, @ViewBuilder _ view: () -> some View) {
            self.id = id
            self.view = AnyView(view())
        }
    }

    var minWidth: CGFloat = 280
    let slots: [Slot]
    @State private var width: CGFloat = 0

    private static let spacing: CGFloat = 16

    var body: some View {
        let columns = max(1, min(slots.count, Int((width + Self.spacing) / (minWidth + Self.spacing))))
        VStack(spacing: Self.spacing) {
            ForEach(Array(stride(from: 0, to: slots.count, by: columns)), id: \.self) { start in
                HStack(alignment: .top, spacing: Self.spacing) {
                    ForEach(slots[start..<min(start + columns, slots.count)]) { $0.view }
                }
                // Lets every card in the row stretch to the tallest one.
                .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity)
        .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
    }
}

/// A wide card and a narrow one side by side, stacked when the column is too narrow
/// for both. Both stretch to the taller.
struct SplitRow<Wide: View, Narrow: View>: View {
    var narrowWidth: CGFloat = 310
    var wideMinWidth: CGFloat = 360
    @ViewBuilder var wide: Wide
    @ViewBuilder var narrow: Narrow

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .top, spacing: 16) {
                wide.frame(minWidth: wideMinWidth, idealWidth: wideMinWidth, maxWidth: .infinity)
                narrow.frame(width: narrowWidth)
            }
            .fixedSize(horizontal: false, vertical: true)
            VStack(spacing: 16) {
                wide
                narrow
            }
        }
    }
}

struct Page<Subtitle: View, Content: View>: View {
    let title: String
    @ViewBuilder var subtitle: Subtitle
    @ViewBuilder var content: Content

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                VStack(alignment: .leading, spacing: 6) {
                    Text(title)
                        .font(.system(size: 30, weight: .bold))
                        .lineLimit(1)
                    subtitle
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
                .padding(.bottom, 6)
                content
            }
            .padding(.horizontal, 28)
            .padding(.top, 4)
            .padding(.bottom, 28)
            .frame(maxWidth: 1320, alignment: .leading)
            .frame(maxWidth: .infinity)
        }
        .scrollEdgeEffectStyle(.soft, for: .top)
        .background(DashPalette.page.ignoresSafeArea())
    }
}

// MARK: - Window

enum SidebarItem: Hashable {
    case overview
    case account(String)
    case settings
}

struct DashboardView: View {
    static let windowID = "dashboard"

    @Environment(Store.self) private var store
    @State private var selection: SidebarItem? = .overview
    @State private var adding = false

    var body: some View {
        NavigationSplitView {
            DashboardSidebar(selection: $selection, adding: $adding)
                .navigationSplitViewColumnWidth(min: 210, ideal: 236, max: 300)
        } detail: {
            detail
                .safeAreaInset(edge: .bottom, spacing: 0) { toast }
                .animation(.smooth, value: store.notice)
                .animation(.smooth, value: store.lastError)
                .toolbar {
                    ToolbarSpacer(.flexible)
                    ToolbarItemGroup {
                        Button("Refresh", systemImage: "arrow.clockwise") { Task { await store.refresh() } }
                            .disabled(store.loading)
                            .help("Refresh usage")
                        Button("Add Account", systemImage: "plus") { adding = true }
                            .help("Add an account")
                    }
                }
        }
        .navigationTitle(title)
        .toolbar(removing: .title)
        .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
        .sheet(isPresented: $adding) {
            VStack(alignment: .trailing, spacing: 12) {
                AddAccountView { adding = false }
                Button("Close") {
                    store.cancelLogin()
                    adding = false
                }
                .buttonStyle(.glass)
            }
            .environment(store)
            .padding(20)
            .frame(width: 400)
        }
        .onAppear {
            store.refreshIfStale()
            if store.loginProvider != nil { adding = true }
        }
        .onChange(of: store.loginProvider) { _, pending in
            adding = pending != nil
        }
        .onChange(of: store.accounts) { _, accounts in
            if case .account(let id) = selection, !accounts.contains(where: { $0.id == id }) {
                selection = .overview
            }
        }
    }

    @ViewBuilder
    private var detail: some View {
        switch selection ?? .overview {
        case .overview:
            OverviewPage(selection: $selection, adding: $adding)
        case .account(let id):
            if let account = store.accounts.first(where: { $0.id == id }) {
                AccountPage(account: account)
                    .id(account.id)
            } else {
                OverviewPage(selection: $selection, adding: $adding)
            }
        case .settings:
            SettingsPage()
        }
    }

    private var title: String {
        switch selection ?? .overview {
        case .overview: "Overview"
        case .settings: "Settings"
        case .account(let id): store.accounts.first { $0.id == id }?.label ?? "AIU"
        }
    }

    @ViewBuilder
    private var toast: some View {
        if let (text, symbol, color) = toastMessage {
            Label(text, systemImage: symbol)
                .foregroundStyle(color)
                .font(.callout.weight(.medium))
                .lineLimit(3)
                .textSelection(.enabled)
                .padding(.horizontal, 16)
                .padding(.vertical, 10)
                .glassEffect(.regular, in: .capsule)
                .padding(.horizontal, 24)
                .padding(.bottom, 18)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }

    private var toastMessage: (String, String, Color)? {
        if let error = store.lastError, !store.accounts.isEmpty { return (error, "exclamationmark.triangle.fill", DashPalette.warn) }
        if let notice = store.notice { return (notice, "checkmark.circle.fill", .primary) }
        return nil
    }
}

// MARK: - Sidebar

struct DashboardSidebar: View {
    @Environment(Store.self) private var store
    @Binding var selection: SidebarItem?
    @Binding var adding: Bool

    var body: some View {
        List(selection: $selection) {
            Label("Overview", systemImage: "square.grid.2x2")
                .tag(SidebarItem.overview)
            ForEach(Provider.allCases) { provider in
                let accounts = store.group(provider)
                if !accounts.isEmpty {
                    Section {
                        ForEach(accounts) { account in
                            SidebarAccountRow(account: account)
                                .tag(SidebarItem.account(account.id))
                        }
                    } header: {
                        HStack(spacing: 6) {
                            LogoView(provider: provider, size: 11, color: provider.logoColor)
                            Text(provider.name)
                        }
                    }
                }
            }
            Section {
                Label("Settings", systemImage: "gearshape")
                    .tag(SidebarItem.settings)
            }
        }
        .safeAreaInset(edge: .top, spacing: 0) { brand }
        .safeAreaInset(edge: .bottom, spacing: 0) { footer }
    }

    private var brand: some View {
        HStack(spacing: 9) {
            Image(nsImage: NSApp.applicationIconImage)
                .resizable()
                .interpolation(.high)
                .frame(width: 26, height: 26)
            Text("AIU")
                .font(.title2.weight(.bold))
            Spacer()
        }
        .padding(.horizontal, 18)
        .padding(.top, 2)
        .padding(.bottom, 8)
        .accessibilityElement(children: .combine)
    }

    private var footer: some View {
        VStack(alignment: .leading, spacing: 12) {
            Button {
                adding = true
            } label: {
                Label("Add Account", systemImage: "plus.circle.fill")
                    .font(.body.weight(.medium))
            }
            .buttonStyle(.plain)
            .foregroundStyle(.tint)
            HStack(spacing: 7) {
                if store.loading {
                    ProgressView().controlSize(.mini)
                    Text("Refreshing…")
                } else if let updatedAt = store.updatedAt {
                    Image(systemName: "clock")
                    Text("Updated \(updatedAt.formatted(date: .omitted, time: .shortened))")
                }
            }
            .font(.callout)
            .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 20)
        .padding(.top, 10)
        .padding(.bottom, 16)
    }
}

struct SidebarAccountRow: View {
    let account: Account

    var body: some View {
        Label {
            HStack(spacing: 6) {
                Text(account.label).lineLimit(1)
                if account.active {
                    Circle().fill(DashPalette.good).frame(width: 6, height: 6)
                        .help("In use by \(account.kind.client)")
                }
                Spacer(minLength: 4)
                if let warning = account.warning {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .font(.caption)
                        .foregroundStyle(DashPalette.warn)
                        .help(warning)
                }
                Text(account.headroom.map { "\(Int($0.rounded()))%" } ?? "–")
                    .font(.callout)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
        } icon: {
            HeadroomRing(left: account.headroom, color: account.kind.brand)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken)
    }

    private var spoken: String {
        var parts = [account.label]
        if account.active { parts.append("in use by \(account.kind.client)") }
        parts.append(account.headroom.map { "\(Int($0.rounded()))% left" } ?? "no reading")
        if let warning = account.warning { parts.append(warning) }
        return parts.joined(separator: ", ")
    }
}

// MARK: - Interactive date/time & copy helpers

func compactAbsoluteDate(_ date: Date, now: Date) -> String {
    if Calendar.current.isDate(date, inSameDayAs: now) {
        return date.formatted(date: .omitted, time: .shortened)
    }
    return date.formatted(.dateTime.weekday(.abbreviated).month(.abbreviated).day().hour().minute())
}

func fullAbsoluteDate(_ date: Date) -> String {
    date.formatted(.dateTime.weekday(.abbreviated).month(.abbreviated).day().year().hour().minute())
}

/// Displays a relative or absolute timestamp without changing layout, shows the
/// opposite form on hover, and flips all timestamps in the app on click.
struct FlipTimeText: View {
    @AppStorage("showAbsoluteDates") private var showAbsolute = false
    let relative: String
    let absolute: String
    var relativeTooltip: String?
    var absoluteTooltip: String?

    var body: some View {
        Text(showAbsolute ? absolute : relative)
            .help(tooltip)
            .contentShape(.rect)
            .onTapGesture { showAbsolute.toggle() }
            .pointerStyle(.link)
    }

    private var tooltip: String {
        if showAbsolute {
            return "\(relativeTooltip ?? relative) — click to switch"
        }
        return "\(absoluteTooltip ?? absolute) — click to switch"
    }
}

struct CopyCommandButton: View {
    let title: String
    let command: String
    var helpText: String = ""
    @State private var copied = false

    var body: some View {
        Button {
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(command, forType: .string)
            copied = true
            Task {
                try? await Task.sleep(for: .seconds(2))
                copied = false
            }
        } label: {
            Label(copied ? "Copied" : title, systemImage: copied ? "checkmark" : "document.on.document")
        }
        .help(helpText.isEmpty ? "Copy `\(command)`" : helpText)
    }
}
