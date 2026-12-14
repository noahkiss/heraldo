import UserNotifications
import XCTest
@testable import HeraldoKit

final class ApprovalTests: XCTestCase {
    override func tearDown() {
        ApprovalStub.requests = []
        super.tearDown()
    }

    /// The stored examples in schema/examples decode, with the approval.
    func testDecodesStoredExamples() throws {
        let dir = URL(filePath: #filePath).deletingLastPathComponent()
            .appending(path: "../../../../schema/examples/stored").standardized
        let pending = try JSON.decoder.decode(Event.self, from: Data(contentsOf: dir.appending(path: "message-approval-pending.json")))
        let a = try XCTUnwrap(pending.approval)
        XCTAssertEqual(a.id, "apr_01JBA6Z0000000000000000001")
        XCTAssertEqual(a.eventID, pending.id)
        XCTAssertEqual(a.state, Approval.pending)
        XCTAssertEqual(a.allow.map(\.id), ["allow", "canary"])
        XCTAssertEqual(a.deny.map(\.label), ["Hold"])
        XCTAssertEqual(a.onTimeout, "deny")
        XCTAssertNotNil(a.expiresAt)
        XCTAssertTrue(a.isOpen(at: a.createdAt!))
        XCTAssertFalse(a.isOpen(at: a.expiresAt!))
        XCTAssertEqual(a.choice("canary")?.allows, true)
        XCTAssertEqual(a.choice("deny")?.allows, false)
        XCTAssertNil(a.choice("nope"))

        let answered = try JSON.decoder.decode(Event.self, from: Data(contentsOf: dir.appending(path: "message-approval-answered.json")))
        let b = try XCTUnwrap(answered.approval)
        XCTAssertEqual(b.state, Approval.answered)
        XCTAssertEqual(b.answer?.choice, "allow")
        XCTAssertEqual(b.answer?.allows, true)
        XCTAssertEqual(b.answer?.note, "Go ahead after lunch.")
        XCTAssertEqual(b.outcomeEventID, answered.id)
        XCTAssertEqual(b.outcomeText, "Answered: Deploy")
        XCTAssertFalse(b.isOpen())
    }

    /// The answer goes to POST /v1/approvals/{id}/answer with the write token.
    func testAnswerRequest() async throws {
        let client = stubClient()
        let a = try await client.answerApproval(id: "apr_01", ApprovalAnswerInput(choice: "deny", note: "  "))
        XCTAssertEqual(a.state, Approval.answered)
        XCTAssertEqual(a.answer?.outcome, "deny")
        let r = try XCTUnwrap(ApprovalStub.requests.first)
        XCTAssertEqual(r.method, "POST")
        XCTAssertEqual(r.path, "/v1/approvals/apr_01/answer")
        XCTAssertEqual(r.auth, "Bearer w")
        // A blank note is left out.
        XCTAssertEqual(r.body, #"{"choice":"deny"}"#)

        // A second answer: the server's 409 comes through.
        do {
            _ = try await client.answerApproval(id: "apr_closed", ApprovalAnswerInput(choice: "allow"))
            XCTFail("no error")
        } catch let e as HeraldoError {
            XCTAssertEqual(e.status, 409)
        }

        // Reading uses the read token.
        _ = try await client.approval(id: "apr_01")
        XCTAssertEqual(ApprovalStub.requests.last?.auth, "Bearer r")
        XCTAssertEqual(ApprovalStub.requests.last?.method, "GET")

        // Without a write token there is no answer.
        let readOnly = HeraldoClient(baseURL: URL(string: "https://heraldo.example")!, readToken: "r", session: stubSession())
        do {
            _ = try await readOnly.answerApproval(id: "apr_01", ApprovalAnswerInput(choice: "allow"))
            XCTFail("no error")
        } catch let e as HeraldoError {
            XCTAssertEqual(e, .notConfigured("The write token"))
        }
    }

    func testPushInfoAndActions() throws {
        let info = try XCTUnwrap(PushInfo(userInfo: ["heraldo": [
            "id": "01E", "kind": "message",
            "approval": ["id": "apr_01", "allow": [["id": "ship", "label": "Ship"], ["id": "canary", "label": "Canary"]],
                         "deny": [["id": "no", "label": "Not now"]]],
        ] as [String: Any]]))
        let a = try XCTUnwrap(info.approval)
        XCTAssertEqual(a.allow.map(\.id), ["ship", "canary"])
        XCTAssertEqual(PushCategory.approvalChoice(action: PushCategory.approvalAllowAction, info), "ship")
        XCTAssertEqual(PushCategory.approvalChoice(action: PushCategory.approvalDenyAction, info), "no")
        XCTAssertEqual(PushCategory.approvalChoice(action: PushCategory.approvalChoicePrefix + "canary", info), "canary")
        XCTAssertNil(PushCategory.approvalChoice(action: PushCategory.ackAction, info))

        // The approval's own category: first allow, first deny, then the rest;
        // deny is destructive, and every button needs the device unlocked.
        let c = ApprovalCategories.category(for: a)
        XCTAssertEqual(c.identifier, "approval:apr_01")
        XCTAssertEqual(c.actions.map(\.title), ["Ship", "Not now", "Canary"])
        XCTAssertEqual(c.actions.map(\.identifier), ["approval.choice.ship", "approval.choice.no", "approval.choice.canary"])
        XCTAssertFalse(c.actions[0].options.contains(.destructive))
        XCTAssertTrue(c.actions[1].options.contains(.destructive))
        XCTAssertTrue(c.actions.allSatisfy { $0.options.contains(.authenticationRequired) && !$0.options.contains(.foreground) })

        // A push without an approval has none.
        XCTAssertNil(PushInfo(userInfo: ["heraldo": ["id": "01E"]])?.approval)
    }

    func testMergeKeepsTheNewestApprovalCategories() {
        let fixed = Set(ApprovalCategories.fixed)
        var set = fixed
        for i in 0..<(ApprovalCategories.keep + 5) {
            let id = String(format: "apr_%02d", i)
            let c = ApprovalCategories.category(for: PushApproval(id: id, allow: [ApprovalChoice(id: "allow", label: "Yes")], deny: []))
            set = ApprovalCategories.merge(set, adding: [c])
        }
        let mine = set.map(\.identifier).filter { $0.hasPrefix("approval:") }.sorted()
        XCTAssertEqual(mine.count, ApprovalCategories.keep)
        XCTAssertEqual(mine.first, "approval:apr_05")
        XCTAssertTrue(fixed.allSatisfy { f in set.contains { $0.identifier == f.identifier } })
        // The app's launch set keeps the approvals' own categories.
        let relaunched = ApprovalCategories.merge(set, adding: Array(fixed))
        XCTAssertEqual(relaunched.filter { $0.identifier.hasPrefix("approval:") }.count, ApprovalCategories.keep)
    }

    func testRevisionsRefreshApprovals() {
        var rev = Dictionary(uniqueKeysWithValues: Revisions.parts.keys.map { ($0, Int64(1)) })
        let a = Revisions(boot: "b", rev: rev)
        rev["approvals"] = 2
        let b = Revisions(boot: "b", rev: rev)
        XCTAssertEqual(b.plan(since: a), .parts([.approvals]))
    }

    private func stubSession() -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [ApprovalStub.self]
        return URLSession(configuration: config)
    }

    private func stubClient() -> HeraldoClient {
        HeraldoClient(baseURL: URL(string: "https://heraldo.example")!, readToken: "r", writeToken: "w", session: stubSession())
    }
}

/// A server with one approval, apr_01, and one already closed, apr_closed.
private final class ApprovalStub: URLProtocol {
    struct Seen { var method, path, auth, body: String }
    nonisolated(unsafe) static var requests: [Seen] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let data = request.httpBody ?? request.httpBodyStream.map(Self.read) ?? Data()
        let path = request.url?.path ?? ""
        Self.requests.append(Seen(method: request.httpMethod ?? "", path: path,
                                  auth: request.value(forHTTPHeaderField: "Authorization") ?? "",
                                  body: String(decoding: data, as: UTF8.self)))
        let approval = #"{"id":"apr_01","event_id":"01E","state":"answered","title":"Deploy?","source":"deploy","allow":[{"id":"allow","label":"Ship"}],"deny":[{"id":"deny","label":"Hold"}],"created_at":"2026-10-26T12:05:00Z","answer":{"choice":"deny","label":"Hold","outcome":"deny","at":"2026-10-26T12:06:00Z","by":"phone"}}"#
        let (status, answer) = path.contains("apr_closed")
            ? (409, #"{"error":"the approval is no longer pending"}"#)
            : (200, approval)
        let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil,
                                       headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(answer.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}

    private static func read(_ stream: InputStream) -> Data {
        stream.open()
        defer { stream.close() }
        var data = Data()
        var buf = [UInt8](repeating: 0, count: 4096)
        while stream.hasBytesAvailable {
            let n = stream.read(&buf, maxLength: buf.count)
            if n <= 0 { break }
            data.append(buf, count: n)
        }
        return data
    }
}
