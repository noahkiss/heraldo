import XCTest
@testable import HeraldoKit

final class PendingAnswersTests: XCTestCase {
    private let t0 = Date(timeIntervalSince1970: 1_800_000_000)

    private func answer(_ id: String, _ choice: String = "allow", at: Date? = nil) -> PendingAnswer {
        PendingAnswer(approvalID: id, eventID: "ev-" + id, choice: choice, queuedAt: at ?? t0)
    }

    func testOutcomeOfStatus() {
        XCTAssertEqual(PendingAnswerOutcome.of(status: 200), .sent)
        XCTAssertEqual(PendingAnswerOutcome.of(status: 409), .closed)
        XCTAssertEqual(PendingAnswerOutcome.of(status: 404), .closed)
        XCTAssertEqual(PendingAnswerOutcome.of(status: nil), .unreached)
        for s in [408, 429, 500, 502, 503] { XCTAssertEqual(PendingAnswerOutcome.of(status: s), .retry, "\(s)") }
        for s in [400, 401, 403, 422] { XCTAssertEqual(PendingAnswerOutcome.of(status: s), .failed, "\(s)") }
    }

    /// A second tap on one approval replaces its answer; others stay in order.
    func testAddReplacesTheSameApproval() {
        var q = PendingAnswers()
        q.add(answer("a"))
        q.add(answer("b"))
        q.add(answer("a", "deny"))
        XCTAssertEqual(q.entries.map(\.approvalID), ["b", "a"])
        XCTAssertEqual(q.entry("a")?.choice, "deny")
    }

    func testSentAndClosedRemove() {
        var q = PendingAnswers([answer("a"), answer("b")])
        XCTAssertEqual(q.record("a", .sent), .removed)
        XCTAssertEqual(q.record("b", .closed), .removed)
        XCTAssertTrue(q.isEmpty)
        XCTAssertNil(q.record("a", .sent), "an entry already gone")
    }

    func testFailedGivesUpAtOnce() {
        var q = PendingAnswers([answer("a")])
        XCTAssertEqual(q.record("a", .failed), .gaveUp)
        XCTAssertTrue(q.isEmpty)
    }

    /// Retries count up, and the last allowed one gives up.
    func testRetryKeepsUntilMaxAttempts() {
        var q = PendingAnswers([answer("a")])
        for n in 1..<PendingAnswers.maxAttempts {
            XCTAssertEqual(q.record("a", .retry), .kept)
            XCTAssertEqual(q.entry("a")?.attempts, n)
        }
        XCTAssertEqual(q.record("a", .retry), .gaveUp)
        XCTAssertTrue(q.isEmpty)
    }

    /// A request that reached no server keeps the entry and counts no try.
    func testUnreachedKeepsWithoutCounting() {
        var q = PendingAnswers([answer("a")])
        for _ in 0..<(PendingAnswers.maxAttempts * 2) {
            XCTAssertEqual(q.record("a", .unreached), .kept)
        }
        XCTAssertEqual(q.entry("a")?.attempts, 0)
    }

    func testDropExpired() {
        var q = PendingAnswers([answer("old", at: t0), answer("new", at: t0.addingTimeInterval(6 * 24 * 3600))])
        let now = t0.addingTimeInterval(PendingAnswers.maxAge + 60)
        XCTAssertEqual(q.dropExpired(now: now).map(\.approvalID), ["old"])
        XCTAssertEqual(q.entries.map(\.approvalID), ["new"])
    }

    func testStoreRoundTrip() throws {
        let suite = "PendingAnswersTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let store = PendingAnswerStore(defaults: defaults)
        XCTAssertTrue(store.load().isEmpty)

        var a = answer("a")
        a.attempts = 3
        store.update { $0.add(a); $0.add(self.answer("b", "deny")) }
        XCTAssertEqual(store.load().entries, [a, answer("b", "deny")])

        store.update { _ = $0.record("a", .sent); _ = $0.record("b", .closed) }
        XCTAssertNil(defaults.object(forKey: PendingAnswerStore.key), "an empty queue leaves no key")
    }

    func testStoreSkipsBadEntries() throws {
        let suite = "PendingAnswersTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set([["approval": "a"], ["approval": "b", "choice": "allow", "queued": t0]], forKey: PendingAnswerStore.key)
        XCTAssertEqual(PendingAnswerStore(defaults: defaults).load().entries.map(\.approvalID), ["b"])
    }

    /// The button of an approval's own category answers with its choice id.
    func testApprovalChoiceOfOwnCategoryButton() throws {
        let info = try XCTUnwrap(PushInfo(userInfo: ["heraldo": [
            "id": "ev1",
            "approval": ["id": "apr_1", "allow": [["id": "allow", "label": "Ship it"], ["id": "allow-2", "label": "Looks good"]],
                         "deny": [["id": "deny", "label": "Hold"]]],
        ]]))
        XCTAssertEqual(PushCategory.approvalChoice(action: "approval.choice.allow-2", info), "allow-2")
        let category = ApprovalCategories.category(for: try XCTUnwrap(info.approval))
        XCTAssertEqual(category.actions.map(\.identifier),
                       ["approval.choice.allow", "approval.choice.deny", "approval.choice.allow-2"])
    }

    func testDeadline() async {
        let quick = Task { 1 }
        let inTime = await Deadline.wait(for: quick, seconds: 5)
        XCTAssertTrue(inTime)
        let slow = Task { () -> Int in
            try? await Task.sleep(nanoseconds: 2_000_000_000)
            return 2
        }
        let late = await Deadline.wait(for: slow, seconds: 0.05)
        XCTAssertFalse(late)
        let v = await slow.value
        XCTAssertEqual(v, 2, "the task keeps running past the deadline")
    }
}
