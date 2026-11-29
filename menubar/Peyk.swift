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

struct Actions: Decodable {
    let included: Int
    let used: Int
    let resetsAt: Date

    enum CodingKeys: String, CodingKey {
        case included, used
        case resetsAt = "resets_at"
    }
}

/// One quota as the phone's header bars show it: the percentage left, and
/// the words its menu line says.
struct Meter: Hashable {
    let left: Int
    let line: String
}

/// Claude's 5-hour and 7-day windows, as board.js usageLeft reads them: a
/// window past its reset, or one Claude Code no longer reports, is whole.
func claudeMeters(_ u: Usage?, now: Date) -> [Meter] {
    guard let u, u.fiveHour != nil || u.sevenDay != nil else { return [] }
    return windowMeters("Claude", u.fiveHour, u.sevenDay, now: now)
}

func windowMeters(_ name: String, _ fiveHour: Window?, _ sevenDay: Window?, now: Date) -> [Meter] {
    [("5h", fiveHour), ("7d", sevenDay)].map { label, w in
        guard let w, w.resetsAt > now else { return Meter(left: 100, line: "\(name) \(label): 100% left") }
        let left = max(0, min(100, Int((100 - w.used).rounded())))
        return Meter(left: left, line: "\(name) \(label): \(left)% left · resets in \(ago(w.resetsAt.timeIntervalSince(now)))")
    }
}

/// Each Antigravity pool's two windows, as board.js antigravityLeft reads
/// them: the menu lists every pool, and the icon shows the tightest pool
/// for each window, as board.js tightest picks it.
func antigravityMeters(_ u: Usage?, now: Date) -> (bars: [Meter], lines: [Meter]) {
    let pools = (u?.antigravity ?? []).map { windowMeters("Antigravity \($0.name)", $0.fiveHour, $0.sevenDay, now: now) }
    guard !pools.isEmpty else { return ([], []) }
    let bars = (0..<2).map { i in pools.map { $0[i] }.min { $0.left < $1.left }! }
    return (bars, pools.flatMap { $0 })
}

/// The month's included Actions minutes left, as board.js actionsLeft reads
/// them: a month past its reset is whole again.
func actionsMeter(_ a: Actions?, now: Date) -> Meter? {
    guard let a, a.included > 0 else { return nil }
    let used = a.resetsAt > now ? max(0, min(a.included, a.used)) : 0
    let left = a.included - used
    return Meter(left: Int((100 * Double(left) / Double(a.included)).rounded()),
                 line: "GitHub Actions: \(left.formatted()) of \(a.included.formatted()) minutes left")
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

struct AntigravityMeters: Equatable {
    var bars: [Meter] = []
    var lines: [Meter] = []
}

struct Snapshot: Equatable {
    var state: AgentState = .starting
    var detail: [String] = []
    var claude: [Meter] = []
    var antigravity = AntigravityMeters()
    var actions: Meter?
}

struct IconKey: Equatable {
    let state: AgentState
    let claude: [Int]
    let antigravity: [Int]
    let actions: Int?

    init(_ s: Snapshot) {
        state = s.state
        claude = Array(s.claude.prefix(2).map(\.left))
        antigravity = Array(s.antigravity.bars.prefix(2).map(\.left))
        actions = s.actions?.left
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
        var line = "Up \(ago(now.timeIntervalSince(h.startedAt)))"
        if let r = h.refreshedAt { line += " · refreshed \(ago(now.timeIntervalSince(r))) ago" }
        var detail = [line, "Watching \(h.workers) worker\(h.workers == 1 ? "" : "s")"]
        if let e = h.unreachable { detail.insert("Can't reach Firestore: \(e.prefix(80))", at: 0) }
        let ag = antigravityMeters(h.usage, now: now)
        let snapshot = Snapshot(
            state: state,
            detail: detail,
            claude: claudeMeters(h.usage, now: now),
            antigravity: AntigravityMeters(bars: ag.bars, lines: ag.lines),
            actions: actionsMeter(h.actions, now: now)
        )
        return (snapshot, h.pid)
    }

    let job = readJob()
    let state: AgentState
    var detail: [String] = []
    var watchPID: Int32?
    switch (job.loaded, job.running) {
    case (false, _):
        state = .stopped
        detail = ["Starts again at login"]
    case (true, true):
        state = .starting
        detail = ["Connecting to Firestore…"]
        watchPID = job.pid
    case (true, false):
        state = (job.lastExit ?? 0) != 0 ? .crashed : .starting
        if let line = lastLog() { detail = [String(line.prefix(80))] }
    }
    return (Snapshot(state: state, detail: detail), watchPID)
}

final class Model: ObservableObject {
    @Published private(set) var snapshot = Snapshot()
    private(set) var iconImage: NSImage
    /// The last check's answer: nil until checked, then the version or why
    /// the check failed.
    @Published var version: Version?
    @Published var updateNote: String?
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
        updateNote = "Checking…"
        DispatchQueue.global(qos: .userInitiated).async {
            let (status, out) = peyk("check-update")
            let v = status == 0 ? try? JSONDecoder().decode(Version.self, from: out) : nil
            DispatchQueue.main.async {
                self.version = v
                if let v {
                    self.updateNote = v.behind == 0 ? "Up to date at \(v.commit)" : nil
                } else {
                    self.updateNote = "Check failed: \(String(decoding: out, as: UTF8.self).prefix(80))"
                }
            }
        }
    }

    /// Fast-forwards and restarts the agent; a change to this app relaunches
    /// it, which ends this process.
    func update() {
        updating = true
        updateNote = "Updating…"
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
    let meters = snapshot.claude + snapshot.antigravity.bars + (snapshot.actions.map { [$0] } ?? [])
    return (["Peyk agent \(snapshot.state.word)"] + meters.map(\.line)).joined(separator: "; ")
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
    let antigravity = snapshot.antigravity.bars
    let actions = snapshot.actions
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
        let t = NSAffineTransform()
        t.scale(by: 18.0 / 32.0)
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
        return true
    }
    image.isTemplate = true
    image.accessibilityDescription = iconAccessibilityDescription(snapshot)
    return image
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
        let s = model.snapshot
        return MenuBarExtra {
            Text("Peyk agent — \(s.state.word)")
            ForEach(s.detail, id: \.self) { Text($0) }
            if !s.claude.isEmpty || !s.antigravity.lines.isEmpty || s.actions != nil {
                Divider()
                ForEach(s.claude, id: \.self) { m in
                    Button(m.line) { NSWorkspace.shared.open(URL(string: "https://claude.ai/settings/usage")!) }
                }
                ForEach(s.antigravity.lines, id: \.self) { m in
                    Button(m.line) { NSWorkspace.shared.open(URL(string: "https://antigravity.google/docs/cli/commands/usage")!) }
                }
                if let m = s.actions {
                    Button(m.line) { NSWorkspace.shared.open(URL(string: "https://github.com/settings/billing")!) }
                }
            }
            Divider()
            if s.state == .stopped {
                Button("Start") { model.start() }
            } else {
                Button("Restart") { model.restart() }.keyboardShortcut("r")
                Button("Stop") { model.stop() }
            }
            Divider()
            Button("Open Peyk") {
                if let o = model.origin { NSWorkspace.shared.open(o) }
            }
            .disabled(model.origin == nil)
            Button("Show log") { NSWorkspace.shared.open(logURL) }
            Divider()
            if let v = model.version, v.behind > 0 {
                Button("Update (\(v.behind) new commit\(v.behind == 1 ? "" : "s"))") { model.update() }
                    .disabled(model.updating)
            } else {
                Button("Check for updates") { model.checkForUpdates() }
                    .disabled(repo == nil || model.updating)
            }
            if let note = model.updateNote { Text(note) }
            Divider()
            Button("Quit menu bar app") { NSApp.terminate(nil) }.keyboardShortcut("q")
        } label: {
            Image(nsImage: model.iconImage)
        }
        .menuBarExtraStyle(.menu)
    }
}
