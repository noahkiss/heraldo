import Foundation

/// A question a sender asked the owner, with allow and deny choices, and
/// its state (docs/api.md, "Approvals"). An event carries it as
/// `approval`; `GET /v1/approvals/{id}` has it as it stands now.
public struct Approval: Codable, Hashable, Identifiable, Sendable {
    public var id: String
    public var eventID: String
    /// pending, answered or expired.
    public var state: String
    public var title: String
    public var source: String
    public var project: String?
    public var allow: [ApprovalChoice]
    public var deny: [ApprovalChoice]
    public var createdAt: Date?
    public var expiresAt: Date?
    public var onTimeout: String?
    public var answer: ApprovalAnswer?
    public var outcomeEventID: String?

    enum CodingKeys: String, CodingKey {
        case id, state, title, source, project, allow, deny, answer
        case eventID = "event_id"
        case createdAt = "created_at"
        case expiresAt = "expires_at"
        case onTimeout = "on_timeout"
        case outcomeEventID = "outcome_event_id"
    }

    public init(id: String, eventID: String, state: String, title: String, source: String,
                allow: [ApprovalChoice], deny: [ApprovalChoice]) {
        self.id = id
        self.eventID = eventID
        self.state = state
        self.title = title
        self.source = source
        self.allow = allow
        self.deny = deny
    }

    public static let pending = "pending"
    public static let answered = "answered"
    public static let expired = "expired"

    /// No answer yet, and not past its expiry.
    public func isOpen(at now: Date = .now) -> Bool {
        guard state == Self.pending else { return false }
        if let expiresAt, expiresAt <= now { return false }
        return true
    }

    /// The choice with `id`, and whether it allows.
    public func choice(_ id: String) -> (choice: ApprovalChoice, allows: Bool)? {
        if let c = allow.first(where: { $0.id == id }) { return (c, true) }
        if let c = deny.first(where: { $0.id == id }) { return (c, false) }
        return nil
    }

    /// One line on the outcome, such as "Answered: Deploy" or "Expired".
    public var outcomeText: String {
        switch (state, answer) {
        case (Self.answered, let a?): return "Answered: \(a.label)"
        case (Self.expired, let a?): return "Timed out: \(a.label)"
        case (Self.expired, nil): return "Expired with no answer"
        default: return "Waiting for your answer"
        }
    }
}

/// One answer the owner may give: a button.
public struct ApprovalChoice: Codable, Hashable, Identifiable, Sendable {
    /// Every stored choice has one; a sender may leave it out.
    public var id: String
    public var label: String

    public init(id: String, label: String) {
        self.id = id
        self.label = label
    }
}

/// The answer an approval got.
public struct ApprovalAnswer: Codable, Hashable, Sendable {
    public var choice: String
    public var label: String
    /// allow or deny.
    public var outcome: String
    public var note: String?
    public var at: Date?
    /// The token that answered, or timeout.
    public var by: String?

    public var allows: Bool { outcome == "allow" }
}

/// The body of `POST /v1/approvals/{id}/answer`.
public struct ApprovalAnswerInput: Codable, Hashable, Sendable {
    public var choice: String
    public var note: String?

    public init(choice: String, note: String? = nil) {
        self.choice = choice
        self.note = note.flatMap { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0 }
    }
}

struct ApprovalList: Codable, Sendable {
    var approvals: [Approval]
}

public extension HeraldoClient {
    /// One approval as it stands now, with the read token.
    func approval(id: String) async throws -> Approval {
        try await send(request(components: ["v1", "approvals", id], method: "GET", token: readToken))
    }

    /// Approvals newest first; `state` keeps one state. Nil from a server
    /// without approvals.
    func approvals(state: String? = nil, limit: Int = 50) async throws -> [Approval]? {
        var r = request("v1/approvals", method: "GET", token: readToken,
                        query: [URLQueryItem(name: "limit", value: String(limit))]
                            + (state.map { [URLQueryItem(name: "state", value: $0)] } ?? []))
        r.timeoutInterval = 30
        do {
            let list: ApprovalList = try await send(r)
            return list.approvals
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Answers a pending approval with the write token. The first answer
    /// is final: one already answered or expired gives HTTP 409.
    @discardableResult
    func answerApproval(id: String, _ input: ApprovalAnswerInput) async throws -> Approval {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request(components: ["v1", "approvals", id, "answer"], method: "POST", token: writeToken)
        r.httpBody = try JSONEncoder().encode(input)
        return try await send(r)
    }
}
