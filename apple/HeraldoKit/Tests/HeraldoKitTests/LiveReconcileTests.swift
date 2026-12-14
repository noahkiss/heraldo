import XCTest
@testable import HeraldoKit

/// Which server instances the app reports ended after the system ended the
/// activities, such as on an app update.
final class LiveReconcileTests: XCTestCase {
    let now = Date(timeIntervalSince1970: 1_800_000_000)

    func inst(_ id: String, device: String = "dev_me", state: String = "active", age: TimeInterval? = 3600) -> LiveInstance {
        LiveInstance(id: id, device: device, state: state, requestedAt: age.map { now.addingTimeInterval(-$0) })
    }

    func activity(_ instances: [LiveInstance], state: String = "active") -> ActivitySummary {
        ActivitySummary(key: "print", activityID: "act_1", state: state, source: "printer", instances: instances)
    }

    func testEndsActiveInstanceMissingLocally() {
        let acts = [activity([inst("lai_gone"), inst("lai_shown")])]
        XCTAssertEqual(LiveReconcile.toEnd(activities: acts, device: "dev_me", local: ["lai_shown"], now: now), ["lai_gone"])
    }

    func testSkipsRecentRequest() {
        let acts = [activity([inst("lai_new", age: 30), inst("lai_edge", age: 60), inst("lai_unknown", age: nil)])]
        XCTAssertEqual(LiveReconcile.toEnd(activities: acts, device: "dev_me", local: [], now: now), ["lai_edge"],
                       "a push-to-start under 60 seconds old may be in flight; no request time, no report")
    }

    func testSkipsOtherDevices() {
        let acts = [activity([inst("lai_other", device: "dev_other"), inst("lai_mine")])]
        XCTAssertEqual(LiveReconcile.toEnd(activities: acts, device: "dev_me", local: [], now: now), ["lai_mine"])
    }

    func testSkipsOtherStatesAndEndedActivities() {
        let acts = [
            activity([inst("lai_starting", state: "starting"), inst("lai_ended", state: "ended"),
                      inst("lai_never", state: "never-started"), inst("lai_dismissed", state: "dismissed")]),
            activity([inst("lai_old")], state: "ended"),
        ]
        XCTAssertEqual(LiveReconcile.toEnd(activities: acts, device: "dev_me", local: [], now: now), [])
    }

    func testSkipsAlreadyReported() {
        let acts = [activity([inst("lai_a"), inst("lai_b")])]
        XCTAssertEqual(LiveReconcile.toEnd(activities: acts, device: "dev_me", local: [], reported: ["lai_a"], now: now), ["lai_b"])
    }

    func testDecodesRequestedAt() throws {
        let json = #"{"id": "lai_1", "device": "dev_me", "chain": 0, "state": "active", "requested_at": "2026-12-01T10:00:00.123456789Z"}"#
        let i = try JSON.decoder.decode(LiveInstance.self, from: Data(json.utf8))
        XCTAssertNotNil(i.requestedAt)
        let bad = #"{"id": "lai_1", "device": "dev_me", "chain": 0, "state": "active", "requested_at": ""}"#
        XCTAssertNil(try JSON.decoder.decode(LiveInstance.self, from: Data(bad.utf8)).requestedAt)
    }
}
