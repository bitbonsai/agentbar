import Foundation
import SwiftUI

enum LoadState: Equatable, Sendable {
    case loading
    case ready
    case notSignedIn
    case failed(String)
}

struct AccountSwitch: Equatable {
    let providerID: String
    let name: String
}

@MainActor
final class AgentBarModel: ObservableObject {
    @Published private(set) var snapshot: Snapshot?
    @Published private(set) var state: LoadState = .loading
    @Published private(set) var lastUpdated: Date?
    @Published private(set) var isRefreshing = false
    /// The account switch in progress, until the new quota has loaded.
    @Published private(set) var switching: AccountSwitch?

    private var timer: Timer?
    private var loginProcess: Process?
    private var inFlight = false
    private var refreshAgain = false
    private var refreshAgainOnly: String?
    private var switchFinished = false

    init() {
        refresh(force: false)
        timer = Timer.scheduledTimer(withTimeInterval: 300, repeats: true) { [weak self] _ in
            Task { @MainActor in self?.refresh(force: true) }
        }
        if let timer { RunLoop.main.add(timer, forMode: .common) }
    }

    deinit { timer?.invalidate() }

    // MARK: - Derived display values

    var providers: [Provider] { snapshot?.providers ?? [] }
    var okProviders: [Provider] { providers.filter { $0.status == "ok" } }

    /// First healthy provider, for headers that need one identity.
    var provider: Provider? { okProviders.first ?? providers.first }
    var groups: [ModelGroup] { provider?.groups ?? [] }

    var account: String {
        if let account = provider?.account, !account.isEmpty { return account }
        return "Antigravity"
    }

    var updatedText: String {
        guard let lastUpdated else { return "waiting for first read" }
        let seconds = Int(Date().timeIntervalSince(lastUpdated))
        switch seconds {
        case ..<60: return "updated now"
        case ..<3600: return "updated \(seconds / 60)m ago"
        default: return "updated \(seconds / 3600)h ago"
        }
    }

    /// Lowest remaining % across every healthy provider, truncated, as `39%`.
    var menuBarText: String {
        let remaining = okProviders
            .flatMap { $0.groups }
            .flatMap { $0.activeWindows }
            .map(\.remainingPct)
        guard let lowest = remaining.min() else { return "--" }
        return lowest > 0 && lowest < 1 ? "<1%" : "\(Int(lowest))%"
    }

    // MARK: - Loading

    /// `only` re-reads a single provider and keeps the others as they are.
    func refresh(force: Bool, only: String? = nil) {
        guard !inFlight else {
            // A running read may predate an account switch, so follow it with another.
            if force {
                refreshAgainOnly = refreshAgain && refreshAgainOnly != only ? nil : only
                refreshAgain = true
            }
            return
        }
        inFlight = true
        isRefreshing = true
        if snapshot == nil { state = .loading }
        Task.detached(priority: .utility) {
            let result = Self.load(force: force, only: only)
            await MainActor.run {
                self.apply(result)
                self.inFlight = false
                self.isRefreshing = false
                if self.refreshAgain {
                    self.refreshAgain = false
                    self.refresh(force: true, only: self.refreshAgainOnly)
                } else if self.switchFinished {
                    self.switchFinished = false
                    self.switching = nil
                }
            }
        }
    }

    /// Adds or replaces a login through the browser, without a terminal. The
    /// collector keeps the current login until the new one succeeds.
    func signIn(to providerID: String) {
        loginProcess?.terminate()
        loginProcess = runCollector([providerID == "codex" ? "--codex-login" : "--agy-add"]) { [weak self] process, error in
            // A newer sign-in may have replaced this one.
            guard let self, self.loginProcess === process else { return }
            self.loginProcess = nil
            if let error {
                Self.warn("Sign-in did not finish", error)
            } else {
                self.refresh(force: true, only: providerID)
            }
        }
    }

    /// Moves a provider's CLI to another saved account, then reloads its quota.
    func switchAccount(of providerID: String, to account: AccountOption) {
        guard switching == nil else { return }
        if providerID == "antigravity", !Self.confirmSwitchWhileRunning(to: account.name) { return }
        let flag = providerID == "codex" ? "--codex-switch" : "--agy-switch"
        let process = runCollector([flag, account.id]) { [weak self] _, error in
            if let error { Self.warn("Could not switch account", error) }
            self?.switchFinished = true
            self?.refresh(force: true, only: providerID)
        }
        if process != nil { switching = AccountSwitch(providerID: providerID, name: account.name) }
    }

    /// Open agy sessions renew their own login and can write it back, which
    /// undoes a switch. Asks first when any are running.
    private static func confirmSwitchWhileRunning(to name: String) -> Bool {
        let count = runningAgySessions()
        guard count > 0 else { return true }
        let alert = NSAlert()
        alert.messageText = count == 1 ? "An agy session is still running" : "\(count) agy sessions are still running"
        alert.informativeText = "An open session may put the old account back after you switch to \(name). Close it first for a clean switch."
        alert.alertStyle = .warning
        alert.addButton(withTitle: "Switch Anyway")
        alert.addButton(withTitle: "Cancel")
        NSApp.activate(ignoringOtherApps: true)
        return alert.runModal() == .alertFirstButtonReturn
    }

    private static func runningAgySessions() -> Int {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/ps")
        process.arguments = ["-axo", "pid=,ppid=,comm="]
        let stdout = Pipe()
        process.standardOutput = stdout
        guard (try? process.run()) != nil else { return 0 }
        let data = stdout.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return countAgySessions(inProcessList: String(decoding: data, as: UTF8.self))
    }

    /// Counts agy processes, leaving out the ones our collector starts to read quota.
    static func countAgySessions(inProcessList list: String) -> Int {
        let processes = list.split(separator: "\n").compactMap { line -> (pid: Substring, parent: Substring, name: String)? in
            let fields = line.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: true)
            guard fields.count == 3 else { return nil }
            return (fields[0], fields[1], (String(fields[2]) as NSString).lastPathComponent)
        }
        let agy = processes.filter { $0.name == "agy" }
        let ignoredParents = Set(processes.filter { $0.name == "agentbar-collector" }.map(\.pid)).union(agy.map(\.pid))
        return agy.filter { !ignoredParents.contains($0.parent) }.count
    }

    /// Deletes AgentBar's saved copy of an Antigravity login.
    func removeSavedAccount(_ account: AccountOption) {
        runCollector(["--agy-remove", account.id]) { [weak self] _, error in
            if let error { Self.warn("Could not remove account", error) }
            self?.refresh(force: true, only: "antigravity")
        }
    }

    /// Runs a collector action; `done` gets its error text, or nil on success.
    @discardableResult
    private func runCollector(
        _ arguments: [String],
        done: @escaping @MainActor (Process, String?) -> Void
    ) -> Process? {
        guard let binary = Self.collectorURL() else { return nil }
        let process = Process()
        process.executableURL = binary
        process.arguments = arguments
        process.environment = Self.collectorEnvironment()
        process.standardInput = FileHandle.nullDevice
        process.standardOutput = FileHandle.nullDevice
        let stderr = Pipe()
        process.standardError = stderr
        process.terminationHandler = { finished in
            let data = stderr.fileHandleForReading.readDataToEndOfFile()
            let error = finished.terminationStatus == 0 ? nil : String(data: data, encoding: .utf8) ?? ""
            Task { @MainActor in done(finished, error) }
        }
        return (try? process.run()) == nil ? nil : process
    }

    private static func warn(_ title: String, _ detail: String) {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = detail
        alert.alertStyle = .warning
        alert.runModal()
    }

    private func apply(_ result: LoadResult) {
        switch result {
        case .success(let snapshot, let state):
            self.snapshot = snapshot
            self.state = state
            if state == .ready || state == .notSignedIn {
                self.lastUpdated = Date()
            }
        case .failure(let message):
            self.snapshot = nil
            self.state = .failed(message)
        }
    }

    private enum LoadResult: Sendable {
        case success(Snapshot, LoadState)
        case failure(String)
    }

    nonisolated private static func load(force: Bool, only: String?) -> LoadResult {
        guard let binary = collectorURL() else {
            return .failure("agentbar-collector not found. Run macos/build-app.sh or install it into ~/.local/bin.")
        }

        var args = ["--json"]
        if force { args.append("--refresh") }
        if let only { args += ["--only", only] }

        let process = Process()
        process.executableURL = binary
        process.arguments = args
        process.environment = collectorEnvironment()
        let stdout = Pipe()
        let stderr = Pipe()
        process.standardOutput = stdout
        process.standardError = stderr

        do {
            try process.run()
        } catch {
            return .failure("could not start collector: \(error.localizedDescription)")
        }
        let data = stdout.fileHandleForReading.readDataToEndOfFile()
        let errData = stderr.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()

        guard !data.isEmpty else {
            let message = String(data: errData, encoding: .utf8) ?? ""
            return .failure(message.isEmpty ? "collector produced no output" : message)
        }
        do {
            let snapshot = try JSONDecoder().decode(Snapshot.self, from: data)
            guard !snapshot.providers.isEmpty else {
                return .failure("collector returned no providers")
            }
            if snapshot.providers.contains(where: { $0.status == "ok" }) {
                return .success(snapshot, .ready)
            }
            if snapshot.providers.contains(where: { $0.status == "not_signed_in" }) {
                return .success(snapshot, .notSignedIn)
            }
            let message = snapshot.providers.compactMap(\.error).first
                ?? "collector reported an error"
            return .failure(message)
        } catch {
            return .failure("could not decode collector output: \(error.localizedDescription)")
        }
    }

    /// Bundled helper first, then the usual install locations.
    nonisolated private static func collectorURL() -> URL? {
        var candidates: [URL] = []
        if let helpers = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/agentbar-collector") as URL? {
            candidates.append(helpers)
        }
        let home = FileManager.default.homeDirectoryForCurrentUser
        candidates.append(home.appendingPathComponent(".local/bin/agentbar-collector"))
        candidates.append(URL(fileURLWithPath: "/opt/homebrew/bin/agentbar-collector"))
        candidates.append(URL(fileURLWithPath: "/usr/local/bin/agentbar-collector"))
        return candidates.first { FileManager.default.isExecutableFile(atPath: $0.path) }
    }

    /// GUI apps launched from Finder/Spotlight inherit a minimal PATH; append
    /// common CLI install locations so the collector and its child CLIs work.
    nonisolated private static func collectorEnvironment() -> [String: String] {
        var env = ProcessInfo.processInfo.environment
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        let extra = [
            "/opt/homebrew/bin",
            "/usr/local/bin",
            "\(home)/.local/bin",
            "\(home)/.bun/bin"
        ]
        var parts = (env["PATH"] ?? "").split(separator: ":").map(String.init)
        for dir in extra where !parts.contains(dir) {
            parts.append(dir)
        }
        env["PATH"] = parts.joined(separator: ":")
        if let dir = ClaudeAccount.configDir { env["CLAUDE_CONFIG_DIR"] = dir }
        return env
    }
}

/// Optional second Claude login, set with
/// `defaults write <bundle id> claudeConfigDir "~/.claude-personal"`.
enum ClaudeAccount {
    static var configDir: String? {
        guard let dir = UserDefaults.standard.string(forKey: "claudeConfigDir"), !dir.isEmpty else { return nil }
        return (dir as NSString).expandingTildeInPath
    }

    /// Points a terminal command at the same login the collector reads.
    static func command(_ command: String) -> String {
        guard let configDir else { return command }
        let quoted = configDir.replacingOccurrences(of: "'", with: "'\\''")
        return "export CLAUDE_CONFIG_DIR='\(quoted)'; \(command)"
    }
}

// MARK: - Terminal hand-off

enum TerminalLauncher {
    struct AccountAction: Identifiable {
        let id: String
        let title: String
        let command: String
    }

    /// CLI to run for each provider id.
    private static let commands = [
        "antigravity": "agy",
        "opencode": "opencode",
        "claude": "claude",
        "codex": "codex"
    ]

    /// Terminal account actions per provider id.
    static func accountActions(for providerID: String) -> [AccountAction] {
        switch providerID.lowercased() {
        case "antigravity":
            return [
                AccountAction(id: "browser-login", title: "Add another account…", command: "agy login"),
                AccountAction(id: "logout", title: "Log out", command: "agy logout")
            ]
        case "opencode":
            return [
                AccountAction(id: "switch", title: "Switch account…", command: "opencode auth switch"),
                AccountAction(id: "login", title: "Sign in another account…", command: "opencode auth login"),
                AccountAction(id: "logout", title: "Log out", command: "opencode auth logout")
            ]
        case "codex":
            return [
                AccountAction(id: "browser-login", title: "Sign in with another account…", command: "codex login"),
                AccountAction(id: "logout", title: "Log out", command: "codex logout")
            ]
        case "claude":
            return [
                AccountAction(id: "switch", title: "Switch account…", command: ClaudeAccount.command("claude auth logout; claude auth login")),
                AccountAction(id: "logout", title: "Log out", command: ClaudeAccount.command("claude auth logout"))
            ]
        default:
            return []
        }
    }

    /// Opens a terminal running the provider's CLI so the user can sign in or
    /// use it directly.
    static func open(providerID: String) {
        let command = commands[providerID] ?? "agy"
        run(command: providerID == "claude" ? ClaudeAccount.command(command) : command)
    }

    /// Runs a shell command in the user's preferred terminal emulator.
    static func run(command: String) {
        let script = "cd ~ && \(command)"
        let ghosttyScript = "export PATH=\"$HOME/.local/bin:$HOME/.bun/bin:/opt/homebrew/bin:/usr/local/bin:$PATH\"; \(script)"
        let escaped = script
            .replacingOccurrences(of: "\\", with: "\\\\")
            .replacingOccurrences(of: "\"", with: "\\\"")
        let workspace = NSWorkspace.shared

        if let url = workspace.urlForApplication(withBundleIdentifier: "com.mitchellh.ghostty") {
            let process = Process()
            process.executableURL = URL(fileURLWithPath: "/usr/bin/open")
            process.arguments = ["-na", url.path, "--args", "-e", "/bin/zsh", "-lc", ghosttyScript]
            if (try? process.run()) != nil { return }
        }

        if workspace.urlForApplication(withBundleIdentifier: "com.googlecode.iterm2") != nil {
            let source = """
            tell application "iTerm"
                activate
                set newWindow to (create window with default profile)
                tell current session of newWindow to write text "\(escaped)"
            end tell
            """
            if runAppleScript(source) { return }
        }

        let source = """
        tell application "Terminal"
            activate
            do script "\(escaped)"
        end tell
        """
        if runAppleScript(source) { return }
        _ = runAppleScript("tell application \"Terminal\" to activate")
    }

    /// Antigravity is the default hand-off (⌘O).
    static func openAGY() {
        open(providerID: "antigravity")
    }

    @discardableResult
    private static func runAppleScript(_ source: String) -> Bool {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        process.arguments = ["-e", source]
        process.standardError = Pipe()
        do {
            try process.run()
            process.waitUntilExit()
            return process.terminationStatus == 0
        } catch {
            return false
        }
    }
}
