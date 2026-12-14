import Foundation

/// An approval answer given from a notification button and not yet
/// confirmed by the server.
public struct PendingAnswer: Equatable, Sendable {
    public var approvalID: String
    public var eventID: String
    public var choice: String
    /// When the owner tapped the button.
    public var queuedAt: Date
    /// The requests sent so far that ended without a final outcome.
    public var attempts: Int

    public init(approvalID: String, eventID: String, choice: String, queuedAt: Date, attempts: Int = 0) {
        self.approvalID = approvalID
        self.eventID = eventID
        self.choice = choice
        self.queuedAt = queuedAt
        self.attempts = attempts
    }

    // A property list, not Codable: the store is written first thing on
    // the action path of a background launch, and should cost as little
    // as it can there.
    var plist: [String: Any] {
        ["approval": approvalID, "event": eventID, "choice": choice, "queued": queuedAt, "attempts": attempts]
    }

    init?(plist d: [String: Any]) {
        guard let approval = d["approval"] as? String, !approval.isEmpty,
              let choice = d["choice"] as? String, !choice.isEmpty,
              let queued = d["queued"] as? Date else { return nil }
        self.init(approvalID: approval, eventID: d["event"] as? String ?? "", choice: choice,
                  queuedAt: queued, attempts: d["attempts"] as? Int ?? 0)
    }
}

/// How one answer request ended.
public enum PendingAnswerOutcome: Equatable, Sendable {
    /// The server took the answer.
    case sent
    /// The approval was answered elsewhere, expired, or is gone: 409 or 404.
    case closed
    /// A server error, or a busy server: send again later. Counts as a try.
    case retry
    /// No answer from the server at all, such as no network, or no
    /// credentials yet: send again later. Does not count as a try; only
    /// `PendingAnswers.maxAge` bounds it.
    case unreached
    /// The server refused the request for good, such as a bad token.
    case failed

    /// The outcome of an HTTP status; nil when the request got no answer.
    public static func of(status: Int?) -> PendingAnswerOutcome {
        guard let status else { return .unreached }
        switch status {
        case 200..<300: return .sent
        case 404, 409: return .closed
        case 408, 425, 429, 500...: return .retry
        default: return .failed
        }
    }
}

/// The answers waiting to be sent, oldest first. A notification button
/// adds its answer before the first request, so a launch that is
/// suspended or killed mid-request loses nothing; the app sends what is
/// left at the next launch or foreground.
public struct PendingAnswers: Equatable, Sendable {
    /// After this many requests the server answered without a final
    /// outcome (`retry`), the app gives up.
    public static let maxAttempts = 8
    /// An answer older than this is dropped unsent: an approval expires
    /// after 7 days at most.
    public static let maxAge: TimeInterval = 7 * 24 * 3600

    public private(set) var entries: [PendingAnswer]

    public init(_ entries: [PendingAnswer] = []) {
        self.entries = entries
    }

    public var isEmpty: Bool { entries.isEmpty }

    public func entry(_ approvalID: String) -> PendingAnswer? {
        entries.first { $0.approvalID == approvalID }
    }

    /// Adds an answer. A second tap on the same approval replaces the
    /// first: the server keeps whichever arrives first anyway.
    public mutating func add(_ a: PendingAnswer) {
        entries.removeAll { $0.approvalID == a.approvalID }
        entries.append(a)
    }

    public enum Disposition: Equatable, Sendable {
        /// Done: sent, or closed elsewhere. Removed.
        case removed
        /// Kept for the next try.
        case kept
        /// Removed without being sent: a final failure, or too many tries.
        case gaveUp
    }

    /// Records how a request for `approvalID` ended, and what became of
    /// the entry. Nil when the entry is no longer there.
    @discardableResult
    public mutating func record(_ approvalID: String, _ outcome: PendingAnswerOutcome) -> Disposition? {
        guard let i = entries.firstIndex(where: { $0.approvalID == approvalID }) else { return nil }
        switch outcome {
        case .sent, .closed:
            entries.remove(at: i)
            return .removed
        case .failed:
            entries.remove(at: i)
            return .gaveUp
        case .retry:
            entries[i].attempts += 1
            if entries[i].attempts >= Self.maxAttempts {
                entries.remove(at: i)
                return .gaveUp
            }
            return .kept
        case .unreached:
            return .kept
        }
    }

    /// Removes and returns the answers older than `maxAge`.
    public mutating func dropExpired(now: Date = .now) -> [PendingAnswer] {
        let old = entries.filter { now.timeIntervalSince($0.queuedAt) > Self.maxAge }
        entries.removeAll { now.timeIntervalSince($0.queuedAt) > Self.maxAge }
        return old
    }
}

/// Keeps the pending answers in the app group's defaults.
public struct PendingAnswerStore: @unchecked Sendable {
    public static let key = "pendingApprovalAnswers"
    let defaults: UserDefaults

    public init(defaults: UserDefaults = AppGroup.defaults()) {
        self.defaults = defaults
    }

    public func load() -> PendingAnswers {
        let list = defaults.array(forKey: Self.key) as? [[String: Any]] ?? []
        return PendingAnswers(list.compactMap(PendingAnswer.init(plist:)))
    }

    public func save(_ q: PendingAnswers) {
        if q.isEmpty {
            defaults.removeObject(forKey: Self.key)
        } else {
            defaults.set(q.entries.map(\.plist), forKey: Self.key)
        }
    }

    /// Loads, changes and saves the queue; returns what `change` returned.
    @discardableResult
    public func update<T>(_ change: (inout PendingAnswers) -> T) -> T {
        var q = load()
        let out = change(&q)
        save(q)
        return out
    }
}

/// Waits for a task, but not past a deadline.
public enum Deadline {
    /// Whether `task` finished within `seconds`. The task keeps running
    /// when the deadline passes first.
    public static func wait<T: Sendable>(for task: Task<T, Never>, seconds: Double) async -> Bool {
        await withCheckedContinuation { (c: CheckedContinuation<Bool, Never>) in
            let once = Once(c)
            Task {
                _ = await task.value
                once.resume(true)
            }
            Task {
                try? await Task.sleep(nanoseconds: UInt64(max(0, seconds) * 1_000_000_000))
                once.resume(false)
            }
        }
    }

    private final class Once: @unchecked Sendable {
        private let lock = NSLock()
        private var c: CheckedContinuation<Bool, Never>?

        init(_ c: CheckedContinuation<Bool, Never>) { self.c = c }

        func resume(_ v: Bool) {
            lock.lock()
            let c = self.c
            self.c = nil
            lock.unlock()
            c?.resume(returning: v)
        }
    }
}
