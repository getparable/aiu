import SwiftUI

// MARK: - Overview

struct OverviewPage: View {
    @Environment(Store.self) private var store
    @Binding var selection: SidebarItem?
    @Binding var adding: Bool

    var body: some View {
        TimelineView(.everyMinute) { context in
            Page(title: "Overview") {
                Text(subtitle)
            } content: {
                if store.accounts.isEmpty {
                    empty
                } else {
                    cards(now: context.date)
                }
            }
        }
    }

    @ViewBuilder
    private func cards(now: Date) -> some View {
        let providers = Provider.allCases.filter { !store.group($0).isEmpty }
        CardGrid(minWidth: 290, slots: providers.map { provider in
            CardGrid.Slot(provider.id) {
                ProviderCard(provider: provider, selection: $selection, now: now)
            }
        })
        let banked = store.accounts.filter { $0.bankedCount > 0 }
        if banked.isEmpty {
            ResetsCard(selection: $selection, now: now)
        } else {
            SplitRow {
                ResetsCard(selection: $selection, now: now)
            } narrow: {
                BankedCard(accounts: banked, selection: $selection)
            }
        }
    }

    private var empty: some View {
        DashCard(padding: 40) {
            VStack(spacing: 14) {
                if store.updatedAt == nil && store.lastError == nil {
                    ProgressView()
                } else {
                    Image(systemName: store.lastError == nil ? "person.crop.circle.badge.plus" : "exclamationmark.triangle")
                        .font(.system(size: 36))
                        .foregroundStyle(.secondary)
                    Text(store.lastError ?? "No accounts tracked yet")
                        .font(.headline)
                        .multilineTextAlignment(.center)
                        .textSelection(.enabled)
                    Button("Add Account", systemImage: "plus") { adding = true }
                        .buttonStyle(.glassProminent)
                        .controlSize(.large)
                }
            }
            .frame(maxWidth: .infinity)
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
}

struct ProviderCard: View {
    @Environment(Store.self) private var store
    let provider: Provider
    @Binding var selection: SidebarItem?
    let now: Date

    var body: some View {
        let accounts = store.group(provider)
        let lead = accounts.first(where: \.active) ?? store.headline(provider) ?? accounts.first
        let pick = store.recommended(provider)
        DashCard {
            HStack(spacing: 8) {
                LogoView(provider: provider, size: 15, color: provider.logoColor)
                Text(provider.name).font(.headline)
                Spacer(minLength: 8)
                if let pick {
                    Chip(text: pick.allSpent == true ? "all spent" : "use next: \(pick.label)",
                         symbol: pick.allSpent == true ? "clock" : "star.fill",
                         color: pick.allSpent == true ? DashPalette.warn : DashPalette.good)
                } else if !provider.supportsSwitch {
                    Chip(text: "read only", symbol: "eye")
                }
            }
            if let lead {
                Figure(value: lead.headroom.map { "\(Int($0.rounded()))%" } ?? "–", unit: "left",
                       color: (lead.headroom ?? 100) <= 0 ? DashPalette.spent : .primary)
                    .padding(.top, 14)
                Text(leadCaption(lead))
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            VStack(spacing: 12) {
                ForEach(accounts) { account in
                    Button {
                        selection = .account(account.id)
                    } label: {
                        row(account)
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(.top, 18)
            Spacer(minLength: 0)
            if let pick, pick.allSpent != true, !pick.active, pick.canSwitch {
                Button {
                    Task { await store.switchTo(pick) }
                } label: {
                    Banner(text: "Switch \(provider.client) to \(pick.label)", symbol: "arrow.right.circle.fill", color: .accentColor) {
                        Image(systemName: "chevron.right").font(.caption.weight(.bold))
                    }
                }
                .buttonStyle(.plain)
                .disabled(store.switching)
                .help(pick.why ?? "Point \(provider.client) at \(pick.label)")
                .padding(.top, 18)
            }
        }
    }

    private func leadCaption(_ account: Account) -> String {
        var parts = [account.label]
        if account.active { parts.append("in use") }
        if let window = account.primaryWindow, window.isKnown {
            parts.append(window.label)
        }
        return parts.joined(separator: " · ")
    }

    private func row(_ account: Account) -> some View {
        let window = account.primaryWindow
        return VStack(spacing: 6) {
            HStack(spacing: 6) {
                Text(account.label).font(.body.weight(.medium)).lineLimit(1)
                if account.active { Circle().fill(DashPalette.good).frame(width: 6, height: 6) }
                if account.warning != nil {
                    Image(systemName: "exclamationmark.triangle.fill").font(.caption).foregroundStyle(DashPalette.warn)
                }
                Spacer(minLength: 8)
                if let window {
                    Text(window.leftText)
                        .foregroundStyle(window.isSpent ? DashPalette.spent : Color.primary)
                    Text("·").foregroundStyle(.tertiary)
                    if let resetsAt = window.resetsAt {
                        FlipTimeText(
                            relative: compactInterval(until: resetsAt, from: now),
                            absolute: compactAbsoluteDate(resetsAt, now: now),
                            relativeTooltip: "Resets in \(compactInterval(until: resetsAt, from: now))",
                            absoluteTooltip: "Resets \(fullAbsoluteDate(resetsAt))"
                        )
                        .foregroundStyle(.secondary)
                    } else {
                        Text("idle").foregroundStyle(.secondary)
                    }
                }
            }
            .font(.callout)
            .monospacedDigit()
            if let window {
                LimitBar(window: window, color: window.isSpent ? DashPalette.spent : provider.brand, now: now)
            }
        }
        .contentShape(.rect)
        .help(account.warning ?? "Show \(account.label)")
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([account.label, account.active ? "in use" : nil, window?.spokenSummary(at: now), account.warning]
            .compactMap { $0 }.joined(separator: ", "))
    }
}

struct ResetsCard: View {
    @Environment(Store.self) private var store
    @Binding var selection: SidebarItem?
    let now: Date

    private struct Entry: Identifiable {
        let account: Account
        let window: UsageWindow
        let at: Date
        var id: String { account.id + window.key }
    }

    var body: some View {
        let entries = store.accounts
            .flatMap { account in
                account.shownWindows.compactMap { window in
                    window.resetsAt.flatMap { $0 > now && window.percent > 0 ? Entry(account: account, window: window, at: $0) : nil }
                }
            }
            .sorted { $0.at < $1.at }
            .prefix(6)
        DashCard {
            HStack {
                Text("Coming back").font(.headline)
                Spacer()
                Text("next resets").font(.callout).foregroundStyle(.secondary)
            }
            if entries.isEmpty {
                Text("Nothing to come back: every window is idle or full.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding(.top, 14)
            } else {
                VStack(spacing: 0) {
                    ForEach(Array(entries.enumerated()), id: \.element.id) { index, entry in
                        if index > 0 { Divider().opacity(0.5) }
                        Button {
                            selection = .account(entry.account.id)
                        } label: {
                            row(entry)
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(.top, 8)
            }
        }
    }

    private func row(_ entry: Entry) -> some View {
        HStack(spacing: 12) {
            ZStack {
                Circle().fill(entry.account.kind.brand.opacity(0.16))
                LogoView(provider: entry.account.kind, size: 13, color: entry.account.kind.logoColor)
            }
            .frame(width: 30, height: 30)
            VStack(alignment: .leading, spacing: 2) {
                Text("\(entry.account.label) · \(entry.window.label)")
                    .font(.body.weight(.medium))
                    .lineLimit(1)
                Text("\(Int(entry.window.percent.rounded()))% comes back")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            Spacer(minLength: 8)
            VStack(alignment: .trailing, spacing: 2) {
                FlipTimeText(
                    relative: compactInterval(until: entry.at, from: now),
                    absolute: compactAbsoluteDate(entry.at, now: now),
                    relativeTooltip: "Resets in \(compactInterval(until: entry.at, from: now))",
                    absoluteTooltip: "Resets \(fullAbsoluteDate(entry.at))"
                )
                .font(.body.weight(.semibold))
                .monospacedDigit()
                Text(entry.at.formatted(.dateTime.weekday(.abbreviated).hour().minute()))
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .help("Resets \(fullAbsoluteDate(entry.at))")
            }
        }
        .padding(.vertical, 9)
        .contentShape(.rect)
    }
}

struct BankedCard: View {
    let accounts: [Account]
    @Binding var selection: SidebarItem?

    var body: some View {
        let total = accounts.reduce(0) { $0 + $1.bankedCount }
        DashCard {
            HStack {
                Text("Banked resets").font(.headline)
                Spacer()
                Image(systemName: "arrow.counterclockwise.circle").foregroundStyle(.secondary)
            }
            Figure(value: "\(total)", unit: "ready")
                .padding(.top, 14)
            VStack(spacing: 10) {
                ForEach(accounts) { account in
                    Button {
                        selection = .account(account.id)
                    } label: {
                        HStack(spacing: 8) {
                            LogoView(provider: account.kind, size: 13, color: account.kind.logoColor)
                            Text(account.label).lineLimit(1)
                            Spacer(minLength: 8)
                            HStack(spacing: 3) {
                                ForEach(0..<min(account.bankedCount, 5), id: \.self) { _ in
                                    RoundedRectangle(cornerRadius: 2).fill(account.kind.brand).frame(width: 8, height: 8)
                                }
                            }
                            Text("\(account.bankedCount)").monospacedDigit().foregroundStyle(.secondary)
                        }
                        .font(.callout)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(.top, 16)
        }
    }
}

// MARK: - Account

struct AccountPage: View {
    @Environment(Store.self) private var store
    let account: Account
    @State private var focusKey: String?

    private var focus: UsageWindow? {
        account.shownWindows.first { $0.key == focusKey } ?? account.primaryWindow
    }

    var body: some View {
        TimelineView(.everyMinute) { context in
            Page(title: account.label) {
                header
            } content: {
                content(now: context.date)
            }
        }
        .toolbar {
            if account.canSwitch && !account.active {
                ToolbarSpacer(.fixed, placement: .primaryAction)
                ToolbarItem(placement: .primaryAction) {
                    Button("Switch to \(account.label)", systemImage: "arrow.left.arrow.right") {
                        Task { await store.switchTo(account) }
                    }
                    .labelStyle(.titleAndIcon)
                    .buttonStyle(.glassProminent)
                    .disabled(store.switching)
                    .help("Point \(account.kind.client) at \(account.label)")
                }
            }
        }
        .task(id: account.id) {
            if account.bankedResets != nil { await store.loadResetDetails(account) }
        }
    }

    private var header: some View {
        HStack(spacing: 8) {
            LogoView(provider: account.kind, size: 13, color: account.kind.logoColor)
            Text([account.email, account.tier].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "))
                .textSelection(.enabled)
                .lineLimit(1)
            if account.active {
                Chip(text: "in use", symbol: "circle.fill", color: DashPalette.good)
            }
            if account.recommended == true && account.allSpent != true {
                Chip(text: "use next", symbol: "star.fill", color: .accentColor)
            }
            if !account.kind.supportsSwitch {
                Chip(text: "read only", symbol: "eye")
            }
        }
    }

    @ViewBuilder
    private func content(now: Date) -> some View {
        if let error = account.error {
            Banner(text: error, symbol: "exclamationmark.triangle.fill", color: DashPalette.warn)
        }
        if let stale = account.stale {
            if let cmd = account.agySafeCommand {
                Banner(text: stale.capitalizedFirst, symbol: "clock.arrow.circlepath", color: DashPalette.warn) {
                    CopyCommandButton(title: account.agySafeCommandTitle, command: cmd, helpText: account.agySafeCommandHelp)
                        .buttonStyle(.glass)
                }
            } else {
                Banner(text: stale.capitalizedFirst, symbol: "clock.arrow.circlepath", color: DashPalette.warn)
            }
        }
        if account.needsLogin || account.login.state == "expiring" {
            Banner(text: account.login.message.capitalizedFirst, symbol: "key.fill", color: DashPalette.warn) {
                if account.kind.supportsLogin {
                    Button("Relink…") { store.beginLogin(account.kind, label: "", account: account) }
                        .buttonStyle(.glass)
                        .disabled(store.loginProvider != nil)
                }
            }
        }
        if let window = focus {
            let burn = BurnDownCard(account: account, window: window, focusKey: $focusKey, now: now)
            let pace = PaceCard(window: window, provider: account.kind, now: now)
            SplitRow { burn } narrow: { pace }
        }
        CardGrid(minWidth: 280, slots: lowerSlots(now: now))
    }

    private func lowerSlots(now: Date) -> [CardGrid.Slot] {
        var slots: [CardGrid.Slot] = []
        if !account.shownWindows.isEmpty {
            slots.append(CardGrid.Slot("limits") {
                LimitsCard(account: account, focused: focus?.key, focusKey: $focusKey, now: now)
            })
        }
        if let resets = account.bankedResets {
            slots.append(CardGrid.Slot("banked") {
                DashCard { BankedResetControls(account: account, resets: resets, embedded: true) }
            })
        }
        slots.append(CardGrid.Slot("account") { AccountInfoCard(account: account) })
        return slots
    }
}

struct BurnDownCard: View {
    let account: Account
    let window: UsageWindow
    @Binding var focusKey: String?
    let now: Date

    private var color: Color { window.isSpent ? DashPalette.spent : account.kind.brand }

    private var picker: some View {
        Picker("Window", selection: Binding(get: { window.key }, set: { focusKey = $0 })) {
            ForEach(account.shownWindows, id: \.key) { Text($0.label).tag($0.key) }
        }
        .labelsHidden()
    }

    var body: some View {
        DashCard {
            HStack(alignment: .firstTextBaseline) {
                Text("Burn-down").font(.headline).fixedSize()
                Spacer(minLength: 12)
                if account.shownWindows.count > 1 {
                    ViewThatFits(in: .horizontal) {
                        picker.pickerStyle(.segmented).fixedSize()
                        picker.pickerStyle(.menu).fixedSize()
                    }
                }
            }
            HStack(alignment: .firstTextBaseline, spacing: 10) {
                Figure(value: window.leftText, unit: "left", color: window.isSpent ? DashPalette.spent : .primary)
                if let pace = window.pace(at: now), !window.isSpent {
                    Chip(text: pace.label, symbol: pace.symbol, color: pace == .on ? .secondary : pace.color)
                }
            }
            .padding(.top, 12)
            if window.openedAt != nil {
                BurnChart(window: window, color: color, now: now, lineWidth: 2.5, filled: true, grid: true)
                    .frame(minHeight: 150, maxHeight: .infinity)
                    .padding(.top, 14)
                HStack {
                    if let openedAt = window.openedAt {
                        FlipTimeText(
                            relative: "Opened \(openedAt.formatted(date: .abbreviated, time: .shortened))",
                            absolute: "Opened \(fullAbsoluteDate(openedAt))",
                            relativeTooltip: "Opened \(openedAt.formatted(.relative(presentation: .named)))",
                            absoluteTooltip: "Opened \(openedAt.formatted(.relative(presentation: .named))) (\(fullAbsoluteDate(openedAt)))"
                        )
                    }
                    Spacer()
                    if let resetsAt = window.resetsAt {
                        FlipTimeText(
                            relative: "Resets \(resetsAt.formatted(date: .abbreviated, time: .shortened))",
                            absolute: "Resets \(fullAbsoluteDate(resetsAt))",
                            relativeTooltip: "Resets in \(compactInterval(until: resetsAt, from: now))",
                            absoluteTooltip: "Resets in \(compactInterval(until: resetsAt, from: now)) (\(fullAbsoluteDate(resetsAt)))"
                        )
                    }
                }
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.top, 8)
            } else {
                Text(window.note(at: now))
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding(.top, 14)
            }
        }
    }
}

struct PaceCard: View {
    @AppStorage("showAbsoluteDates") private var showAbsoluteDates = false
    let window: UsageWindow
    let provider: Provider
    let now: Date

    var body: some View {
        DashCard {
            Text("Pace").font(.headline)
            if let rate = window.burnRate(at: now) {
                Figure(value: rate.formatted(.number.precision(.fractionLength(0...1))) + "×", unit: "even pace")
                    .padding(.top, 12)
            } else {
                Figure(value: "–", unit: "even pace").padding(.top, 12)
            }
            Text(window.note(at: now, absolute: showAbsoluteDates))
                .font(.callout)
                .foregroundStyle(window.noteColor(at: now))
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 2)
                .help(window.resetsAt.map { resetsAt in
                    showAbsoluteDates
                        ? "Resets in \(compactInterval(until: resetsAt, from: now)) — click to switch"
                        : "Resets \(fullAbsoluteDate(resetsAt)) — click to switch"
                } ?? "")
                .contentShape(.rect)
                .onTapGesture {
                    if window.resetsAt != nil { showAbsoluteDates.toggle() }
                }
                .pointerStyle(window.resetsAt != nil ? .link : .default)
            PaceGauge(window: window, color: window.isSpent ? DashPalette.spent : provider.brand, now: now)
                .frame(height: 150)
                .padding(.top, 14)
            Spacer(minLength: 0)
            if let resetsAt = window.resetsAt {
                Label {
                    FlipTimeText(
                        relative: resetsAt.formatted(.dateTime.weekday(.wide).hour().minute()),
                        absolute: fullAbsoluteDate(resetsAt),
                        relativeTooltip: "Resets in \(compactInterval(until: resetsAt, from: now))",
                        absoluteTooltip: "Resets \(fullAbsoluteDate(resetsAt)) (in \(compactInterval(until: resetsAt, from: now)))"
                    )
                } icon: {
                    Image(systemName: "arrow.counterclockwise")
                }
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.top, 10)
            }
        }
    }
}

struct LimitsCard: View {
    let account: Account
    let focused: String?
    @Binding var focusKey: String?
    let now: Date

    var body: some View {
        DashCard {
            Text("Limits").font(.headline)
            VStack(spacing: 4) {
                ForEach(account.shownWindows, id: \.key) { window in
                    let focused = window.key == focused
                    Button {
                        focusKey = window.key
                    } label: {
                        VStack(spacing: 6) {
                            HStack {
                                Text(window.label).font(.body.weight(.medium))
                                Spacer()
                                Text(window.leftText)
                                    .foregroundStyle(window.isSpent ? DashPalette.spent : Color.primary)
                                Text("·").foregroundStyle(.tertiary)
                                if let resetsAt = window.resetsAt {
                                    FlipTimeText(
                                        relative: compactInterval(until: resetsAt, from: now),
                                        absolute: compactAbsoluteDate(resetsAt, now: now),
                                        relativeTooltip: "Resets in \(compactInterval(until: resetsAt, from: now))",
                                        absoluteTooltip: "Resets \(fullAbsoluteDate(resetsAt))"
                                    )
                                    .foregroundStyle(.secondary)
                                } else {
                                    Text("idle").foregroundStyle(.secondary)
                                }
                            }
                            .font(.callout)
                            .monospacedDigit()
                            LimitBar(window: window, color: window.isSpent ? DashPalette.spent : account.kind.brand, now: now)
                        }
                        .padding(.horizontal, 10)
                        .padding(.vertical, 8)
                        .background(focused ? Color.primary.opacity(0.06) : .clear, in: .rect(cornerRadius: 10, style: .continuous))
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(window.spokenSummary(at: now))
                    .accessibilityAddTraits(focused ? .isSelected : [])
                }
            }
            .padding(.top, 10)
            .padding(.horizontal, -10)
        }
    }
}

struct AccountInfoCard: View {
    @Environment(Store.self) private var store
    @AppStorage("showAbsoluteDates") private var showAbsoluteDates = false
    let account: Account

    var body: some View {
        DashCard {
            Text("Account").font(.headline)
            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 14, verticalSpacing: 8) {
                loginRow
                if let tier = account.tier, !tier.isEmpty { line("Plan", tier) }
                if let org = account.distinctOrgName { line("Organization", org) }
                line("Client", account.active ? "In use by \(account.kind.client)" : account.kind.client)
                if account.kind == .antigravity {
                    if let home = account.displayAgyHome {
                        line("Home", home, color: account.isPrimaryAgyHome ? DashPalette.warn : .primary)
                    } else {
                        line("Home", "Not recorded — use isolated login", color: DashPalette.warn)
                    }
                }
                if let fetchedAt = account.fetchedAt {
                    GridRow {
                        Text("Read").foregroundStyle(.secondary)
                        FlipTimeText(
                            relative: fetchedAt.formatted(.relative(presentation: .named)),
                            absolute: fullAbsoluteDate(fetchedAt),
                            relativeTooltip: "Read \(fetchedAt.formatted(.relative(presentation: .named)))",
                            absoluteTooltip: "Read \(fullAbsoluteDate(fetchedAt))"
                        )
                    }
                }
                if account.recommended == true, let why = account.why { line("Use next", why) }
            }
            .font(.callout)
            .padding(.top, 12)
            Spacer(minLength: 16)
            HStack {
                if account.kind.supportsLogin {
                    Button("Relink…", systemImage: "globe") {
                        store.beginLogin(account.kind, label: "", account: account)
                    }
                    .disabled(store.loginProvider != nil)
                } else if let cmd = account.agySafeCommand {
                    CopyCommandButton(title: account.agySafeCommandTitle, command: cmd, helpText: account.agySafeCommandHelp)
                }
                Spacer()
                Button("Remove…", role: .destructive) { Task { await store.remove(account) } }
            }
            .buttonStyle(.glass)
        }
    }

    @ViewBuilder
    private var loginRow: some View {
        let color: Color = account.needsLogin ? DashPalette.spent : account.login.state == "expiring" ? DashPalette.warn : .primary
        if account.kind == .antigravity, !account.needsLogin, let fetchedAt = account.fetchedAt {
            GridRow {
                Text("Login").foregroundStyle(.secondary)
                FlipTimeText(
                    relative: account.login.message.capitalizedFirst,
                    absolute: "Updated \(compactAbsoluteDate(fetchedAt, now: Date())) via agy",
                    relativeTooltip: account.login.message.capitalizedFirst,
                    absoluteTooltip: "Updated \(fullAbsoluteDate(fetchedAt)) via agy"
                )
                .foregroundStyle(color)
            }
        } else {
            line("Login", account.login.message.capitalizedFirst, color: color)
        }
    }

    private func line(_ name: String, _ value: String, color: Color = .primary) -> some View {
        GridRow {
            Text(name).foregroundStyle(.secondary)
            Text(value).foregroundStyle(color).textSelection(.enabled).lineLimit(2)
        }
    }
}
