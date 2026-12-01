// The Peyk menu bar app: shows whether the laptop agent is publishing and
// starts, stops or restarts its launchd job.
import AppKit
import SwiftUI

let env = ProcessInfo.processInfo.environment
let agentLabel = "com.peyk.agent"
let home = FileManager.default.homeDirectoryForCurrentUser
let healthURL = home.appendingPathComponent(".peyk/agent.json")
let healthDirURL = healthURL.deletingLastPathComponent()
let logURL = home.appendingPathComponent(".peyk/agent.log")
let plistPath = home.appendingPathComponent("Library/LaunchAgents/\(agentLabel).plist").path
let repo = env["PEYK_REPO"]
let domain = "gui/\(getuid())"

enum AgentState: Equatable {
    case running, unreachable, starting, crashed, stopped

    var word: String {
        switch self {
        case .running: "running"
        case .unreachable: "offline on the phone"
        case .starting: "starting"
        case .crashed: "restarting after a crash"
        case .stopped: "stopped"
        }
    }

    var badge: String {
        switch self {
        case .running: "Running"
        case .unreachable: "Offline"
        case .starting: "Starting"
        case .crashed: "Crashed"
        case .stopped: "Stopped"
        }
    }
}

/// What `peyk check-update` prints: the checkout against its upstream.
struct Version: Decodable {
    let commit: String
    let behind: Int
}

/// Runs this checkout's own peyk binary.
func peyk(_ args: String...) -> (status: Int32, output: Data) {
    guard let repo else { return (-1, Data()) }
    let p = Process()
    p.executableURL = URL(fileURLWithPath: repo).appendingPathComponent("bin/peyk")
    p.arguments = args
    p.currentDirectoryURL = URL(fileURLWithPath: repo)
    let pipe = Pipe()
    p.standardOutput = pipe
    p.standardError = pipe
    do { try p.run() } catch { return (-1, Data("\(error)".utf8)) }
    let data = pipe.fileHandleForReading.readDataToEndOfFile()
    p.waitUntilExit()
    return (p.terminationStatus, data)
}

struct Health: Decodable {
    let pid: Int32
    let startedAt: Date
    let refreshedAt: Date?
    let workers: Int
    let unreachable: String?
    let usage: Usage?
    let actions: Actions?

    enum CodingKeys: String, CodingKey {
        case pid, workers, unreachable, usage, actions
        case startedAt = "started_at"
        case refreshedAt = "refreshed_at"
    }
}

struct Window: Decodable {
    let used: Double
    let resetsAt: Date

    enum CodingKeys: String, CodingKey {
        case used
        case resetsAt = "resets_at"
    }
}

struct Usage: Decodable {
    let fiveHour: Window?
    let sevenDay: Window?
    let antigravity: [Pool]?

    enum CodingKeys: String, CodingKey {
        case fiveHour = "five_hour"
        case sevenDay = "seven_day"
        case antigravity
    }
}

/// One Antigravity quota, shared by a group of models such as Gemini.
struct Pool: Decodable {
    let name: String
    let fiveHour: Window?
    let sevenDay: Window?

    enum CodingKeys: String, CodingKey {
        case name
        case fiveHour = "five_hour"
        case sevenDay = "seven_day"
    }
}

struct RepoUsage: Decodable, Hashable {
    let repo: String
    let minutes: Int

    var shortName: String {
        repo.split(separator: "/").last.map(String.init) ?? repo
    }
}

struct Actions: Decodable {
    let included: Int
    let used: Int
    let resetsAt: Date
    let repos: [RepoUsage]?

    enum CodingKeys: String, CodingKey {
        case included, used, repos
        case resetsAt = "resets_at"
    }
}

enum QuotaKind: Hashable {
    case claude, antigravity, actions
}

/// One quota window: the percentage left, its reset countdown when active, and
/// its accessibility description.
struct Meter: Hashable {
    let left: Int
    let resetIn: String?
    let line: String
}

/// One provider row in the quota table: Claude Code or an Antigravity pool.
struct QuotaRow: Hashable, Identifiable {
    let id: String
    let kind: QuotaKind
    let name: String
    let subtitle: String?
    let fiveHour: Meter
    let sevenDay: Meter
    let url: URL
}

struct ActionsDetail: Hashable {
    let left: Int
    let included: Int
    let pct: Int
    let resetIn: String?
    let repos: [RepoUsage]
    let line: String
    let url: URL
}

private let claudeUsageURL = URL(string: "https://claude.ai/settings/usage")!
private let antigravityUsageURL = URL(string: "https://antigravity.google/docs/cli/commands/usage")!
private let githubBillingURL = URL(string: "https://github.com/settings/billing")!

/// Claude's 5-hour and 7-day windows, as board.js usageLeft reads them: a
/// window past its reset, or one Claude Code no longer reports, is whole.
func claudeMeters(_ u: Usage?, now: Date) -> [Meter] {
    guard let u, u.fiveHour != nil || u.sevenDay != nil else { return [] }
    return windowMeters("Claude", u.fiveHour, u.sevenDay, now: now)
}

func windowMeters(_ name: String, _ fiveHour: Window?, _ sevenDay: Window?, now: Date) -> [Meter] {
    [("5h", fiveHour), ("7d", sevenDay)].map { label, w in
        guard let w, w.resetsAt > now else {
            return Meter(left: 100, resetIn: nil, line: "\(name) \(label): 100% left")
        }
        let left = max(0, min(100, Int((100 - w.used).rounded())))
        let reset = ago(w.resetsAt.timeIntervalSince(now))
        return Meter(left: left, resetIn: reset, line: "\(name) \(label): \(left)% left · resets in \(reset)")
    }
}

/// Each Antigravity pool's two windows, as board.js antigravityLeft reads
/// them: the popover lists every pool, and the icon shows the tightest pool
/// for each window, as board.js tightest picks it.
func antigravityQuotas(_ u: Usage?, now: Date) -> (bars: [Meter], rows: [QuotaRow]) {
    let pools = u?.antigravity ?? []
    guard !pools.isEmpty else { return ([], []) }
    let perPool = pools.map { p -> (meters: [Meter], row: QuotaRow) in
        let ms = windowMeters("Antigravity \(p.name)", p.fiveHour, p.sevenDay, now: now)
        let row = QuotaRow(
            id: "ag-\(p.name)",
            kind: .antigravity,
            name: p.name,
            subtitle: "Antigravity",
            fiveHour: ms[0],
            sevenDay: ms[1],
            url: antigravityUsageURL
        )
        return (ms, row)
    }
    let bars = (0..<2).map { i in perPool.map { $0.meters[i] }.min { $0.left < $1.left }! }
    return (bars, perPool.map(\.row))
}

/// The month's included Actions minutes left, as board.js actionsLeft reads
/// them: a month past its reset is whole again.
func actionsDetail(_ a: Actions?, now: Date) -> ActionsDetail? {
    guard let a, a.included > 0 else { return nil }
    let active = a.resetsAt > now
    let used = active ? max(0, min(a.included, a.used)) : 0
    let left = a.included - used
    let pct = Int((100 * Double(left) / Double(a.included)).rounded())
    let reset = active ? ago(a.resetsAt.timeIntervalSince(now)) : nil
    let repos = active ? (a.repos ?? []).filter { $0.minutes > 0 } : []
    return ActionsDetail(
        left: left,
        included: a.included,
        pct: pct,
        resetIn: reset,
        repos: repos,
        line: "GitHub Actions: \(left.formatted()) of \(a.included.formatted()) minutes left",
        url: githubBillingURL
    )
}

/// What launchd reports about the agent's job.
struct Job {
    var loaded = false
    var running = false
    var pid: Int32?
    var lastExit: Int?
}

func readJob() -> Job {
    let (status, out) = launchctl(["print", "\(domain)/\(agentLabel)"])
    guard status == 0 else { return Job() }
    var job = Job(loaded: true)
    for line in out.split(separator: "\n") {
        let t = line.trimmingCharacters(in: .whitespaces)
        if t == "state = running" { job.running = true }
        if t.hasPrefix("pid = "), let p = Int32(t.dropFirst("pid = ".count)), p > 0 { job.pid = p }
        if t.hasPrefix("last exit code = ") { job.lastExit = Int(t.dropFirst("last exit code = ".count)) }
    }
    return job
}

private enum DateParser {
    // Separate immutable formatters avoid reallocating or mutating formatOptions per timestamp.
    static let fractional: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
    static let whole: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()
}

func parseDate(_ s: String) -> Date? {
    DateParser.fractional.date(from: s) ?? DateParser.whole.date(from: s)
}

func makeHealthDecoder() -> JSONDecoder {
    let d = JSONDecoder()
    d.dateDecodingStrategy = .custom { decoder in
        let s = try decoder.singleValueContainer().decode(String.self)
        guard let date = parseDate(s) else {
            throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: s))
        }
        return date
    }
    return d
}

struct FileID: Equatable {
    let dev: dev_t
    let ino: UInt64
}

struct FileStamp: Equatable {
    let id: FileID
    let mtimeSec: Int
    let mtimeNsec: Int
    let size: off_t
}

func fileStamp(_ path: String) -> FileStamp? {
    var st = stat()
    guard stat(path, &st) == 0 else { return nil }
    return FileStamp(
        id: FileID(dev: st.st_dev, ino: st.st_ino),
        mtimeSec: st.st_mtimespec.tv_sec,
        mtimeNsec: st.st_mtimespec.tv_nsec,
        size: st.st_size
    )
}

func isAlive(_ pid: Int32) -> Bool {
    pid > 0 && kill(pid, 0) == 0
}

func lastLogLine() -> String? {
    guard let handle = try? FileHandle(forReadingFrom: logURL) else { return nil }
    defer { try? handle.close() }
    let end = (try? handle.seekToEnd()) ?? 0
    try? handle.seek(toOffset: end > 4096 ? end - 4096 : 0)
    let text = String(decoding: handle.readDataToEndOfFile(), as: UTF8.self)
    return text.split(separator: "\n").last.map(String.init)
}

func ago(_ seconds: TimeInterval) -> String {
    let s = max(0, Int(seconds))
    if s < 60 { return "\(s)s" }
    if s < 3600 { return "\(s / 60)m" }
    if s < 86400 { return "\(s / 3600)h \(s % 3600 / 60)m" }
    return "\(s / 86400)d \(s % 86400 / 3600)h"
}

struct Snapshot: Equatable {
    var state: AgentState = .starting
    var meta: String = "Connecting to Firestore…"
    var error: String?
    var claude: [Meter] = []
    var antigravityBars: [Meter] = []
    var rows: [QuotaRow] = []
    var actions: ActionsDetail?
}

struct IconKey: Equatable {
    let state: AgentState
    let claude: [Int]
    let antigravity: [Int]
    let actions: Int?

    init(_ s: Snapshot) {
        state = s.state
        claude = Array(s.claude.prefix(2).map(\.left))
        antigravity = Array(s.antigravityBars.prefix(2).map(\.left))
        actions = s.actions?.pct
    }
}

func buildSnapshot(
    health: Health?,
    readJob: () -> Job,
    lastLog: () -> String?,
    now: Date
) -> (snapshot: Snapshot, watchPID: Int32?) {
    if let h = health {
        let state: AgentState = h.unreachable == nil ? .running : .unreachable
        var metaParts = ["Up \(ago(now.timeIntervalSince(h.startedAt)))"]
        if let r = h.refreshedAt { metaParts.append("synced \(ago(now.timeIntervalSince(r))) ago") }
        metaParts.append("\(h.workers) worker\(h.workers == 1 ? "" : "s")")
        let error = h.unreachable.map { "Can't reach Firestore: \($0.prefix(80))" }
        let cc = claudeMeters(h.usage, now: now)
        let ag = antigravityQuotas(h.usage, now: now)
        var rows: [QuotaRow] = []
        if cc.count == 2 {
            rows.append(QuotaRow(
                id: "claude",
                kind: .claude,
                name: "Claude Code",
                subtitle: nil,
                fiveHour: cc[0],
                sevenDay: cc[1],
                url: claudeUsageURL
            ))
        }
        rows.append(contentsOf: ag.rows)
        let snapshot = Snapshot(
            state: state,
            meta: metaParts.joined(separator: " · "),
            error: error,
            claude: cc,
            antigravityBars: ag.bars,
            rows: rows,
            actions: actionsDetail(h.actions, now: now)
        )
        return (snapshot, h.pid)
    }

    let job = readJob()
    let state: AgentState
    var meta = ""
    var error: String?
    var watchPID: Int32?
    switch (job.loaded, job.running) {
    case (false, _):
        state = .stopped
        meta = "Starts again at login"
    case (true, true):
        state = .starting
        meta = "Connecting to Firestore…"
        watchPID = job.pid
    case (true, false):
        state = (job.lastExit ?? 0) != 0 ? .crashed : .starting
        meta = state == .crashed ? "Restarting after a crash" : "Starting agent…"
        if let line = lastLog() { error = String(line.prefix(120)) }
    }
    return (Snapshot(state: state, meta: meta, error: error), watchPID)
}

final class Model: ObservableObject {
    @Published private(set) var snapshot = Snapshot()
    private(set) var iconImage: NSImage
    /// The last check's answer: nil until checked, then the version or why
    /// the check failed.
    @Published var version: Version?
    @Published var updateNote: String?
    @Published var checking = false
    @Published var updating = false
    let origin = env["PEYK_ORIGIN"].flatMap(URL.init(string:))

    private var iconKey: IconKey
    private let workQueue = DispatchQueue(label: "com.peyk.menu.refresh", qos: .utility)
    private let decoder = makeHealthDecoder()
    private var dirSource: DispatchSourceFileSystemObject?
    private var fileSource: DispatchSourceFileSystemObject?
    private var watchedFileID: FileID?
    private var processSource: DispatchSourceProcess?
    private var watchedPID: Int32?
    private var timer: DispatchSourceTimer?
    private var pendingRefresh: DispatchWorkItem?
    private var cachedHealthStamp: FileStamp?
    private var cachedHealth: Health?
    private var lastSnapshot = Snapshot()
    private var wakeObserver: NSObjectProtocol?

    init() {
        let initial = Snapshot()
        self.snapshot = initial
        self.iconKey = IconKey(initial)
        self.iconImage = icon(initial)
        self.lastSnapshot = initial

        wakeObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.didWakeNotification,
            object: nil,
            queue: nil
        ) { [weak self] _ in
            self?.refresh()
        }

        workQueue.async { [weak self] in
            guard let self else { return }
            self.startTimer()
            self.refreshNow()
        }
    }

    deinit {
        if let wakeObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(wakeObserver)
        }
        timer?.cancel()
        pendingRefresh?.cancel()
        dirSource?.cancel()
        fileSource?.cancel()
        processSource?.cancel()
    }

    func refresh() {
        workQueue.async { [weak self] in
            self?.scheduleRefreshOnQueue(delay: 0)
        }
    }

    /// Coarse fallback for relative uptime/reset labels and startup transitions
    /// that do not touch agent.json.
    private func startTimer() {
        let t = DispatchSource.makeTimerSource(queue: workQueue)
        t.schedule(deadline: .now() + 60, repeating: .seconds(60), leeway: .seconds(5))
        t.setEventHandler { [weak self] in
            self?.refreshNow()
        }
        t.resume()
        timer = t
    }

    private func scheduleRefreshOnQueue(delay: TimeInterval) {
        if delay <= 0 {
            pendingRefresh?.cancel()
            pendingRefresh = nil
            refreshNow()
            return
        }
        if pendingRefresh != nil { return }
        let item = DispatchWorkItem { [weak self] in
            guard let self else { return }
            self.pendingRefresh = nil
            self.refreshNow()
        }
        pendingRefresh = item
        workQueue.asyncAfter(deadline: .now() + delay, execute: item)
    }

    // WriteHealth replaces agent.json via temp-file rename, so watching the
    // parent directory catches creation, atomic replacement, and removal.
    private func syncDirWatch() {
        guard dirSource == nil else { return }
        let fd = open(healthDirURL.path, O_EVTONLY)
        guard fd >= 0 else { return }
        let src = DispatchSource.makeFileSystemObjectSource(
            fileDescriptor: fd,
            eventMask: [.write, .delete, .rename],
            queue: workQueue
        )
        src.setEventHandler { [weak self] in
            guard let self, let current = self.dirSource else { return }
            let flags = current.data
            if flags.contains(.delete) || flags.contains(.rename) {
                self.stopDirWatch()
            }
            self.scheduleRefreshOnQueue(delay: 0.05)
        }
        src.setCancelHandler { close(fd) }
        src.resume()
        dirSource = src
    }

    private func stopDirWatch() {
        dirSource?.cancel()
        dirSource = nil
    }

    private func syncFileWatch(currentID: FileID?) {
        guard let currentID else {
            stopFileWatch()
            return
        }
        if fileSource != nil && watchedFileID == currentID {
            return
        }
        stopFileWatch()
        let fd = open(healthURL.path, O_EVTONLY)
        guard fd >= 0 else { return }
        var fst = stat()
        let openedID = fstat(fd, &fst) == 0 ? FileID(dev: fst.st_dev, ino: fst.st_ino) : currentID
        let src = DispatchSource.makeFileSystemObjectSource(
            fileDescriptor: fd,
            eventMask: [.write, .delete, .rename, .extend],
            queue: workQueue
        )
        src.setEventHandler { [weak self] in
            guard let self, let current = self.fileSource else { return }
            let flags = current.data
            if flags.contains(.delete) || flags.contains(.rename) {
                self.stopFileWatch()
            }
            self.scheduleRefreshOnQueue(delay: 0.05)
        }
        src.setCancelHandler { close(fd) }
        src.resume()
        fileSource = src
        watchedFileID = openedID
    }

    private func stopFileWatch() {
        fileSource?.cancel()
        fileSource = nil
        watchedFileID = nil
    }

    private func syncProcessWatch(pid: Int32?) {
        guard let pid, pid > 0 else {
            stopProcessWatch()
            return
        }
        if processSource != nil && watchedPID == pid {
            return
        }
        stopProcessWatch()
        let src = DispatchSource.makeProcessSource(identifier: pid, eventMask: .exit, queue: workQueue)
        src.setEventHandler { [weak self] in
            guard let self else { return }
            self.stopProcessWatch()
            self.scheduleRefreshOnQueue(delay: 0.1)
        }
        src.resume()
        processSource = src
        watchedPID = pid
        if !isAlive(pid) {
            stopProcessWatch()
            scheduleRefreshOnQueue(delay: 0.1)
        }
    }

    private func stopProcessWatch() {
        processSource?.cancel()
        processSource = nil
        watchedPID = nil
    }

    /// The health file names the agent's pid; one left by a killed agent names a
    /// dead process and does not count.
    private func readLiveHealth(stamp: FileStamp?) -> Health? {
        guard let stamp else {
            cachedHealthStamp = nil
            cachedHealth = nil
            return nil
        }
        if stamp == cachedHealthStamp {
            guard let h = cachedHealth, isAlive(h.pid) else {
                cachedHealth = nil
                return nil
            }
            return h
        }
        cachedHealthStamp = stamp
        guard let data = try? Data(contentsOf: healthURL),
              let h = try? decoder.decode(Health.self, from: data),
              isAlive(h.pid) else {
            cachedHealth = nil
            return nil
        }
        cachedHealth = h
        return h
    }

    private func refreshNow() {
        syncDirWatch()
        let stamp = fileStamp(healthURL.path)
        syncFileWatch(currentID: stamp?.id)
        let health = readLiveHealth(stamp: stamp)
        let (next, watchPID) = buildSnapshot(
            health: health,
            readJob: readJob,
            lastLog: lastLogLine,
            now: Date()
        )
        syncProcessWatch(pid: watchPID)
        guard next != lastSnapshot else { return }
        lastSnapshot = next
        DispatchQueue.main.async { [weak self] in
            self?.apply(next)
        }
    }

    private func apply(_ next: Snapshot) {
        let key = IconKey(next)
        if key != iconKey {
            iconKey = key
            iconImage = icon(next)
        } else {
            let desc = iconAccessibilityDescription(next)
            if iconImage.accessibilityDescription != desc {
                iconImage.accessibilityDescription = desc
            }
        }
        snapshot = next
    }

    func act(_ args: String...) {
        DispatchQueue.global(qos: .userInitiated).async {
            let (status, out) = launchctl(args)
            if status != 0 { NSLog("launchctl %@: %@", args.joined(separator: " "), out) }
            self.refresh()
        }
    }

    func checkForUpdates() {
        guard !checking, !updating else { return }
        checking = true
        updateNote = nil
        DispatchQueue.global(qos: .userInitiated).async {
            let (status, out) = peyk("check-update")
            let v = status == 0 ? try? JSONDecoder().decode(Version.self, from: out) : nil
            DispatchQueue.main.async {
                self.checking = false
                self.version = v
                if let v {
                    self.updateNote = v.behind == 0 ? "Up to date · \(v.commit)" : nil
                } else {
                    self.updateNote = "Check failed: \(String(decoding: out, as: UTF8.self).prefix(80))"
                }
            }
        }
    }

    /// Fast-forwards and restarts the agent; a change to this app relaunches
    /// it, which ends this process.
    func update() {
        guard !updating else { return }
        updating = true
        updateNote = nil
        DispatchQueue.global(qos: .userInitiated).async {
            let (status, out) = peyk("update")
            DispatchQueue.main.async {
                self.updating = false
                self.version = nil
                self.updateNote = status == 0 ? "Updated" : "Update failed: \(String(decoding: out, as: UTF8.self).prefix(80))"
                self.refresh()
            }
        }
    }

    func start() { act("bootstrap", domain, plistPath) }
    func stop() { act("bootout", "\(domain)/\(agentLabel)") }
    func restart() {
        DispatchQueue.global(qos: .userInitiated).async {
            let (status, out) = peyk("restart")
            if status != 0 { NSLog("peyk restart: %@", String(decoding: out, as: UTF8.self)) }
            self.refresh()
        }
    }
}

func launchctl(_ args: [String]) -> (status: Int32, output: String) {
    let p = Process()
    p.executableURL = URL(fileURLWithPath: "/bin/launchctl")
    p.arguments = args
    let pipe = Pipe()
    p.standardOutput = pipe
    p.standardError = pipe
    do { try p.run() } catch { return (-1, "\(error)") }
    let data = pipe.fileHandleForReading.readDataToEndOfFile()
    p.waitUntilExit()
    return (p.terminationStatus, String(decoding: data, as: UTF8.self))
}

func iconAccessibilityDescription(_ snapshot: Snapshot) -> String {
    let lines = snapshot.claude.map(\.line)
        + snapshot.antigravityBars.map(\.line)
        + (snapshot.actions.map { [$0.line] } ?? [])
    return (["Peyk agent \(snapshot.state.word)"] + lines).joined(separator: "; ")
}

private func drawPeykMark(state: AgentState, size: CGFloat, in ctx: NSGraphicsContext) {
    let t = NSAffineTransform()
    t.scale(by: size / 32.0)
    t.concat()
    let bubble = NSBezierPath(roundedRect: NSRect(x: 3, y: 3, width: 26, height: 21), xRadius: 8, yRadius: 8)
    let tail = NSBezierPath()
    tail.move(to: NSPoint(x: 6.6, y: 21))
    tail.line(to: NSPoint(x: 5.9, y: 27.4))
    tail.line(to: NSPoint(x: 13.4, y: 23.4))
    tail.close()
    let dots = NSBezierPath()
    for (x, y) in [(12.6, 7.9), (19.4, 7.9), (16.0, 13.9)] {
        dots.move(to: NSPoint(x: x, y: y))
        dots.line(to: NSPoint(x: x + 2.7, y: y + 2.7))
        dots.line(to: NSPoint(x: x, y: y + 5.4))
        dots.line(to: NSPoint(x: x - 2.7, y: y + 2.7))
        dots.close()
    }
    NSColor.black.setFill()
    NSColor.black.setStroke()
    bubble.fill()
    tail.fill()
    ctx.compositingOperation = .destinationOut
    switch state {
    case .running:
        dots.fill()
    case .crashed, .unreachable:
        NSBezierPath(rect: NSRect(x: 14.6, y: 7, width: 2.8, height: 8)).fill()
        NSBezierPath(rect: NSRect(x: 14.6, y: 17, width: 2.8, height: 3)).fill()
    case .starting, .stopped:
        NSBezierPath(roundedRect: NSRect(x: 5.2, y: 5.2, width: 21.6, height: 16.6), xRadius: 5.8, yRadius: 5.8).fill()
        ctx.compositingOperation = .sourceOver
        if state == .starting {
            NSColor.black.withAlphaComponent(0.5).setFill()
            dots.fill()
        } else {
            let slash = NSBezierPath()
            slash.move(to: NSPoint(x: 4, y: 3))
            slash.line(to: NSPoint(x: 28, y: 27))
            slash.lineWidth = 2.4
            slash.lineCapStyle = .round
            slash.stroke()
        }
    }
}

func peykMarkImage(state: AgentState, size: CGFloat = 17) -> NSImage {
    let image = NSImage(size: NSSize(width: size, height: size), flipped: true) { _ in
        guard let ctx = NSGraphicsContext.current else { return false }
        drawPeykMark(state: state, size: size, in: ctx)
        return true
    }
    image.isTemplate = true
    return image
}

/// The Peyk mark, then the phone header's quota bars in one column: Claude
/// Code's two windows, Antigravity's two, and the month's Actions minutes,
/// each group set apart. Each bar fills with what is used. It is a template
/// image so macOS tints it for the menu bar, which leaves no amber or red:
/// a quota running low shows by its bar thinning, as on the phone, to half
/// under 10% left and to a hairline once nothing is.
func icon(_ snapshot: Snapshot) -> NSImage {
    let state = snapshot.state
    let claude = snapshot.claude
    let antigravity = snapshot.antigravityBars
    let actions = snapshot.actions.map { Meter(left: $0.pct, resetIn: $0.resetIn, line: $0.line) }
    let slots: [(y: CGFloat, meter: Meter?)] = [
        (1, claude.first), (4, claude.dropFirst().first),
        (8, antigravity.first), (11, antigravity.dropFirst().first),
        (15, actions),
    ]
    let bars: [(y: CGFloat, left: Int)] = slots.compactMap { slot in slot.meter.map { (slot.y, $0.left) } }
    let barX: CGFloat = 21, barWidth: CGFloat = 16
    let width: CGFloat = bars.isEmpty ? 18 : barX + barWidth
    let image = NSImage(size: NSSize(width: width, height: 18), flipped: true) { _ in
        guard let ctx = NSGraphicsContext.current else { return false }
        ctx.saveGraphicsState()
        defer {
            ctx.restoreGraphicsState()
            for bar in bars {
                let thick: CGFloat = bar.left <= 0 ? 0.5 : bar.left < 10 ? 1 : 2
                let y = bar.y + (2 - thick) / 2
                NSColor.black.withAlphaComponent(0.35).setFill()
                NSBezierPath(roundedRect: NSRect(x: barX, y: y, width: barWidth, height: thick), xRadius: thick / 2, yRadius: thick / 2).fill()
                NSColor.black.setFill()
                let used = barWidth * CGFloat(100 - bar.left) / 100
                if used > 0 {
                    NSBezierPath(roundedRect: NSRect(x: barX, y: y, width: used, height: thick), xRadius: thick / 2, yRadius: thick / 2).fill()
                }
            }
        }
        drawPeykMark(state: state, size: 18, in: ctx)
        return true
    }
    image.isTemplate = true
    image.accessibilityDescription = iconAccessibilityDescription(snapshot)
    return image
}

// Peyk's adaptive palette, matching internal/web/static/app.css in Light and Dark appearances.
private enum Palette {
    static func adaptive(light: NSColor, dark: NSColor) -> Color {
        Color(nsColor: NSColor(name: nil) { appearance in
            appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light
        })
    }

    static let claude = adaptive(
        light: NSColor(red: 0.541, green: 0.247, blue: 0.722, alpha: 1),
        dark: NSColor(red: 0.824, green: 0.608, blue: 0.961, alpha: 1)
    )
    static let antigravity = adaptive(
        light: NSColor(red: 0.184, green: 0.329, blue: 0.784, alpha: 1),
        dark: NSColor(red: 0.541, green: 0.651, blue: 1.0, alpha: 1)
    )
    static let actions = adaptive(
        light: NSColor(red: 0.357, green: 0.404, blue: 0.471, alpha: 1),
        dark: NSColor(red: 0.604, green: 0.651, blue: 0.722, alpha: 1)
    )
    static let ok = adaptive(
        light: NSColor(red: 0.122, green: 0.478, blue: 0.290, alpha: 1),
        dark: NSColor(red: 0.373, green: 0.827, blue: 0.580, alpha: 1)
    )
    static let warn = adaptive(
        light: NSColor(red: 0.604, green: 0.345, blue: 0.0, alpha: 1),
        dark: NSColor(red: 0.941, green: 0.702, blue: 0.353, alpha: 1)
    )
    static let bad = adaptive(
        light: NSColor(red: 0.706, green: 0.204, blue: 0.165, alpha: 1),
        dark: NSColor(red: 1.0, green: 0.541, blue: 0.498, alpha: 1)
    )
    static let claudeMark = Color(red: 0.851, green: 0.467, blue: 0.341)
}

private struct ProviderMark: View {
    let kind: QuotaKind

    var body: some View {
        switch kind {
        case .claude:
            Canvas { ctx, size in
                let c = CGPoint(x: size.width / 2, y: size.height / 2)
                let r = min(size.width, size.height) / 2
                for i in 0..<10 {
                    let angle = Double(i) * (.pi * 2 / 10) - .pi / 2
                    let inner = r * 0.22
                    let outer = r * (i.isMultiple(of: 2) ? 0.92 : 0.76)
                    var path = Path()
                    path.move(to: CGPoint(x: c.x + cos(angle) * inner, y: c.y + sin(angle) * inner))
                    path.addLine(to: CGPoint(x: c.x + cos(angle) * outer, y: c.y + sin(angle) * outer))
                    ctx.stroke(path, with: .color(Palette.claudeMark), style: StrokeStyle(lineWidth: 1.5, lineCap: .round))
                }
            }
            .frame(width: 15, height: 15)
        case .antigravity:
            Canvas { ctx, size in
                let w = size.width, h = size.height
                var arch = Path()
                arch.move(to: CGPoint(x: w * 0.18, y: h * 0.84))
                arch.addQuadCurve(to: CGPoint(x: w * 0.50, y: h * 0.14), control: CGPoint(x: w * 0.34, y: h * 0.20))
                arch.addQuadCurve(to: CGPoint(x: w * 0.82, y: h * 0.84), control: CGPoint(x: w * 0.66, y: h * 0.20))
                ctx.stroke(arch, with: .color(Palette.antigravity), style: StrokeStyle(lineWidth: 2.2, lineCap: .round, lineJoin: .round))
            }
            .frame(width: 15, height: 15)
        case .actions:
            Image(systemName: "play.circle.fill")
                .font(.system(size: 13.5))
                .foregroundStyle(.secondary)
                .frame(width: 15, height: 15)
        }
    }
}

private struct MeterBar: View {
    let left: Int
    let kind: QuotaKind

    private var fill: Color {
        if left <= 0 { return Palette.bad }
        if left < 10 { return Palette.warn }
        switch kind {
        case .claude: return Palette.claude
        case .antigravity: return Palette.antigravity
        case .actions: return Palette.actions
        }
    }

    var body: some View {
        GeometryReader { geo in
            if left <= 0 {
                Capsule()
                    .fill(Palette.bad.opacity(0.85))
                    .frame(height: 2)
                    .frame(maxHeight: .infinity, alignment: .center)
            } else {
                ZStack(alignment: .leading) {
                    Capsule()
                        .fill(left < 10 ? Palette.warn.opacity(0.18) : Color.primary.opacity(0.11))
                    Capsule()
                        .fill(fill.opacity(left < 10 ? 1.0 : 0.82))
                        .frame(width: max(2, geo.size.width * CGFloat(max(0, min(100, left))) / 100.0))
                }
                .frame(height: 4)
            }
        }
        .frame(height: 4)
    }
}

private struct MeterCell: View {
    let meter: Meter
    let kind: QuotaKind

    private var pctColor: Color {
        if meter.left <= 0 { return Palette.bad }
        if meter.left < 10 { return Palette.warn }
        if meter.left == 100 && meter.resetIn == nil { return .secondary }
        return .primary
    }

    private var resetColor: Color {
        if meter.left <= 0 { return Palette.bad }
        if meter.left < 10 { return Palette.warn }
        return Color.secondary.opacity(0.75)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline, spacing: 4) {
                Text("\(meter.left)%")
                    .font(.system(size: 11.5, weight: meter.left == 100 && meter.resetIn == nil ? .medium : .semibold, design: .monospaced))
                    .foregroundStyle(pctColor)
                Spacer(minLength: 2)
                if let reset = meter.resetIn {
                    Text(reset)
                        .font(.system(size: 10))
                        .monospacedDigit()
                        .foregroundStyle(resetColor)
                        .lineLimit(1)
                }
            }
            MeterBar(left: meter.left, kind: kind)
        }
    }
}

// CommandLineTools swiftc ships without SwiftUIMacros, so @StateObject avoids the @State macro.
private final class HoverState: ObservableObject {
    @Published var active = false
}

private struct HoverRowButton<Content: View>: View {
    let action: () -> Void
    @ViewBuilder let content: (_ hovering: Bool) -> Content
    @StateObject private var hover = HoverState()

    var body: some View {
        Button(action: action) {
            content(hover.active)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .background(
            RoundedRectangle(cornerRadius: 8, style: .continuous)
                .fill(hover.active ? Color.primary.opacity(0.08) : .clear)
        )
        .onHover { hover.active = $0 }
    }
}

private struct ControlButton: View {
    let title: String
    let systemImage: String
    var shortcutHint: String? = nil
    var prominent: Bool = false
    var compact: Bool = false
    var disabled: Bool = false
    let action: () -> Void
    @StateObject private var hover = HoverState()

    var body: some View {
        Button(action: action) {
            HStack(spacing: 5) {
                Image(systemName: systemImage)
                    .font(.system(size: 11, weight: .semibold))
                Text(title)
                    .font(.system(size: 12, weight: prominent ? .semibold : .medium))
                if let shortcutHint {
                    Text(shortcutHint)
                        .font(.system(size: 10.5))
                        .foregroundStyle(.tertiary)
                }
            }
            .foregroundStyle(prominent ? Color.white : Color.primary)
            .frame(maxWidth: compact ? nil : .infinity)
            .frame(height: 29)
            .padding(.horizontal, compact ? 10 : 8)
            .background(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .fill(prominent
                          ? Palette.ok.opacity(hover.active ? 0.92 : 1.0)
                          : Color.primary.opacity(hover.active ? 0.13 : 0.07))
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(prominent ? .clear : Color.primary.opacity(0.08), lineWidth: 0.75)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .opacity(disabled ? 0.45 : 1)
        .onHover { hover.active = $0 }
    }
}

private struct PopoverView: View {
    @ObservedObject var model: Model
    @Environment(\.dismiss) private var dismiss

    private let colWidth: CGFloat = 82
    private let colGap: CGFloat = 10

    private var s: Snapshot { model.snapshot }

    private var statusColor: Color {
        switch s.state {
        case .running: Palette.ok
        case .unreachable: Palette.warn
        case .starting: Palette.antigravity
        case .crashed: Palette.bad
        case .stopped: .secondary
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            headerSection
            if !s.rows.isEmpty || s.actions != nil {
                Divider().opacity(0.5).padding(.horizontal, 12)
                quotasSection
            }
            Divider().opacity(0.5).padding(.horizontal, 12)
            controlsSection
            footerSection
        }
        .frame(width: 336)
        .onAppear { model.refresh() }
    }

    private var headerSection: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 9) {
                Image(nsImage: peykMarkImage(state: s.state, size: 17))
                    .frame(width: 28, height: 28)
                    .background(
                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                            .fill(Color.primary.opacity(0.07))
                    )
                    .overlay(
                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                            .strokeBorder(Color.primary.opacity(0.08), lineWidth: 0.75)
                    )

                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 7) {
                        Text("Peyk")
                            .font(.system(size: 13.5, weight: .semibold))
                        HStack(spacing: 5) {
                            Circle()
                                .fill(statusColor)
                                .frame(width: 6, height: 6)
                            Text(s.state.badge)
                                .font(.system(size: 11, weight: .semibold))
                                .foregroundStyle(statusColor)
                        }
                        .padding(.horizontal, 7)
                        .padding(.vertical, 2)
                        .background(Capsule().fill(statusColor.opacity(0.15)))
                    }
                    Text(s.meta)
                        .font(.system(size: 11.5))
                        .monospacedDigit()
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }

                Spacer(minLength: 4)

                if let origin = model.origin {
                    HoverRowButton {
                        NSWorkspace.shared.open(origin)
                        dismiss()
                    } content: { _ in
                        HStack(spacing: 4) {
                            Text("Open")
                                .font(.system(size: 12, weight: .medium))
                            Image(systemName: "arrow.up.right")
                                .font(.system(size: 9.5, weight: .semibold))
                                .foregroundStyle(.secondary)
                        }
                        .padding(.horizontal, 9)
                        .frame(height: 26)
                        .background(
                            RoundedRectangle(cornerRadius: 7, style: .continuous)
                                .fill(Color.primary.opacity(0.07))
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: 7, style: .continuous)
                                .strokeBorder(Color.primary.opacity(0.08), lineWidth: 0.75)
                        )
                    }
                }
            }

            if let err = s.error {
                let tint = s.state == .crashed ? Palette.bad : Palette.warn
                Text(err)
                    .font(.system(size: 11.5))
                    .foregroundStyle(tint)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 9)
                    .padding(.vertical, 7)
                    .background(RoundedRectangle(cornerRadius: 8, style: .continuous).fill(tint.opacity(0.15)))
            } else if let v = model.version, v.behind > 0 {
                HStack(spacing: 8) {
                    HStack(spacing: 4) {
                        Text("\(v.behind) new commit\(v.behind == 1 ? "" : "s")")
                            .font(.system(size: 11.5, weight: .semibold))
                            .foregroundStyle(Palette.antigravity)
                        Text("available")
                            .font(.system(size: 11))
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button(model.updating ? "Updating…" : "Update") {
                        model.update()
                    }
                    .buttonStyle(.plain)
                    .font(.system(size: 11.5, weight: .semibold))
                    .foregroundStyle(Color.white)
                    .padding(.horizontal, 9)
                    .frame(height: 22)
                    .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(Palette.antigravity))
                    .disabled(model.updating)
                    .opacity(model.updating ? 0.55 : 1)
                }
                .padding(.horizontal, 9)
                .padding(.vertical, 7)
                .background(RoundedRectangle(cornerRadius: 8, style: .continuous).fill(Palette.antigravity.opacity(0.15)))
            }
        }
        .padding(.horizontal, 12)
        .padding(.top, 12)
        .padding(.bottom, 10)
    }

    private var quotasSection: some View {
        VStack(spacing: 2) {
            HStack(spacing: colGap) {
                Text("REMAINING")
                    .frame(maxWidth: .infinity, alignment: .leading)
                Text("5 HOURS")
                    .frame(width: colWidth, alignment: .leading)
                Text("7 DAYS")
                    .frame(width: colWidth, alignment: .leading)
            }
            .font(.system(size: 10, weight: .semibold))
            .tracking(0.3)
            .foregroundStyle(.tertiary)
            .padding(.horizontal, 8)
            .padding(.bottom, 4)

            ForEach(s.rows) { row in
                HoverRowButton {
                    NSWorkspace.shared.open(row.url)
                    dismiss()
                } content: { hovering in
                    HStack(spacing: colGap) {
                        HStack(spacing: 7) {
                            ProviderMark(kind: row.kind)
                            VStack(alignment: .leading, spacing: 1) {
                                HStack(spacing: 3) {
                                    Text(row.name)
                                        .font(.system(size: 12.5, weight: .medium))
                                        .lineLimit(1)
                                    if hovering {
                                        Text("↗")
                                            .font(.system(size: 10))
                                            .foregroundStyle(.tertiary)
                                    }
                                }
                                if let sub = row.subtitle {
                                    Text(sub)
                                        .font(.system(size: 10))
                                        .foregroundStyle(.tertiary)
                                }
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)

                        MeterCell(meter: row.fiveHour, kind: row.kind)
                            .frame(width: colWidth)
                        MeterCell(meter: row.sevenDay, kind: row.kind)
                            .frame(width: colWidth)
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, 7)
                }
            }

            if let a = s.actions {
                if !s.rows.isEmpty {
                    Divider().opacity(0.45).padding(.horizontal, 8).padding(.vertical, 3)
                }
                HoverRowButton {
                    NSWorkspace.shared.open(a.url)
                    dismiss()
                } content: { hovering in
                    VStack(alignment: .leading, spacing: 4) {
                        HStack(spacing: colGap) {
                            HStack(spacing: 7) {
                                ProviderMark(kind: .actions)
                                HStack(spacing: 3) {
                                    Text("Actions")
                                        .font(.system(size: 12.5, weight: .medium))
                                    if hovering {
                                        Text("↗")
                                            .font(.system(size: 10))
                                            .foregroundStyle(.tertiary)
                                    }
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)

                            VStack(alignment: .leading, spacing: 4) {
                                HStack(alignment: .firstTextBaseline, spacing: 4) {
                                    Text("\(a.left.formatted()) / \(a.included.formatted()) min")
                                        .font(.system(size: 11.5, weight: .semibold, design: .monospaced))
                                        .foregroundStyle(a.pct <= 0 ? Palette.bad : a.pct < 10 ? Palette.warn : .primary)
                                    Spacer(minLength: 2)
                                    if let reset = a.resetIn {
                                        Text(reset)
                                            .font(.system(size: 10))
                                            .monospacedDigit()
                                            .foregroundStyle(a.pct <= 0 ? Palette.bad : a.pct < 10 ? Palette.warn : Color.secondary.opacity(0.75))
                                    }
                                }
                                MeterBar(left: a.pct, kind: .actions)
                            }
                            .frame(width: colWidth * 2 + colGap)
                        }
                        if !a.repos.isEmpty {
                            HStack(spacing: 8) {
                                ForEach(a.repos.prefix(3), id: \.self) { r in
                                    HStack(spacing: 3) {
                                        Text(r.shortName)
                                            .foregroundStyle(.secondary)
                                        Text("\(r.minutes.formatted())m")
                                            .foregroundStyle(.tertiary)
                                            .monospacedDigit()
                                    }
                                    .font(.system(size: 10.5))
                                }
                            }
                            .padding(.leading, 22)
                        }
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, 7)
                }
            }
        }
        .padding(.horizontal, 6)
        .padding(.vertical, 8)
    }

    private var controlsSection: some View {
        HStack(spacing: 6) {
            if s.state == .stopped {
                ControlButton(title: "Start agent", systemImage: "play.fill", prominent: true) {
                    model.start()
                }
            } else {
                ControlButton(
                    title: "Restart",
                    systemImage: "arrow.clockwise",
                    shortcutHint: "⌘R",
                    disabled: s.state == .starting
                ) {
                    model.restart()
                }
                .keyboardShortcut("r", modifiers: .command)

                ControlButton(title: "Stop", systemImage: "stop.fill") {
                    model.stop()
                }
            }
            ControlButton(title: "Log", systemImage: "doc.text", compact: true) {
                NSWorkspace.shared.open(logURL)
                dismiss()
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
    }

    private var footerSection: some View {
        HStack(spacing: 6) {
            if model.checking || model.updating {
                HStack(spacing: 6) {
                    ProgressView()
                        .controlSize(.mini)
                    Text(model.updating ? "Updating…" : "Checking…")
                        .font(.system(size: 11.5))
                        .foregroundStyle(.secondary)
                }
                .padding(.horizontal, 6)
            } else {
                HoverRowButton {
                    model.checkForUpdates()
                } content: { _ in
                    HStack(spacing: 5) {
                        if model.updateNote == nil {
                            Image(systemName: "arrow.down.circle")
                                .font(.system(size: 11.5))
                        }
                        Text(model.updateNote ?? "Check for updates")
                            .font(.system(size: 11.5))
                            .lineLimit(1)
                    }
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, 7)
                    .frame(height: 24)
                }
                .disabled(repo == nil)
                .opacity(repo == nil ? 0.45 : 1)
            }

            Spacer(minLength: 4)

            HoverRowButton {
                NSApp.terminate(nil)
            } content: { _ in
                HStack(spacing: 4) {
                    Text("Quit")
                        .font(.system(size: 11.5))
                        .foregroundStyle(.secondary)
                    Text("⌘Q")
                        .font(.system(size: 10.5))
                        .foregroundStyle(.tertiary)
                }
                .padding(.horizontal, 7)
                .frame(height: 24)
            }
            .keyboardShortcut("q", modifiers: .command)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 6)
        .background(Color.primary.opacity(0.04))
        .overlay(alignment: .top) {
            Divider().opacity(0.5)
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory)
    }
}

@main
struct PeykMenu: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var delegate
    @StateObject private var model = Model()

    var body: some Scene {
        MenuBarExtra {
            PopoverView(model: model)
        } label: {
            Image(nsImage: model.iconImage)
        }
        .menuBarExtraStyle(.window)
    }
}
