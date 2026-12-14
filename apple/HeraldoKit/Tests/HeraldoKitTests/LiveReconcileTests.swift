import XCTest
@testable import HeraldoKit

/// Which server instances the app reports ended or dismissed after the
/// system ended the activities, such as on an app update.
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
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: ["lai_shown"], now: now),
                       .init(ended: ["lai_gone"]))
    }

    func testSkipsRequestsInsideTheGrace() {
        let acts = [activity([inst("lai_new", age: 30), inst("lai_14m", age: 14 * 60),
                              inst("lai_edge", age: 15 * 60), inst("lai_unknown", age: nil)])]
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: [], now: now),
                       .init(ended: ["lai_edge"]),
                       "a push-to-start under 15 minutes old may be in flight; no request time, no report")
    }

    func testDismissedReportsDismissed() {
        let acts = [activity([inst("lai_removed", age: 30), inst("lai_purged")])]
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: [], dismissed: ["lai_removed"], now: now),
                       .init(ended: ["lai_purged"], dismissed: ["lai_removed"]),
                       "a dismissal is certain, so the grace does not apply; a purged one cannot be told from an update kill")
    }

    func testSkipsOtherDevices() {
        let acts = [activity([inst("lai_other", device: "dev_other"), inst("lai_mine")])]
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: [], dismissed: ["lai_other"], now: now),
                       .init(ended: ["lai_mine"]))
    }

    func testSkipsOtherStatesAndEndedActivities() {
        let acts = [
            activity([inst("lai_starting", state: "starting"), inst("lai_ended", state: "ended"),
                      inst("lai_never", state: "never-started"), inst("lai_dismissed", state: "dismissed")]),
            activity([inst("lai_old")], state: "ended"),
        ]
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: [], dismissed: ["lai_dismissed"], now: now),
                       .init())
    }

    func testSkipsAlreadyReported() {
        let acts = [activity([inst("lai_a"), inst("lai_b"), inst("lai_c")])]
        XCTAssertEqual(LiveReconcile.reports(activities: acts, device: "dev_me", shown: [], dismissed: ["lai_c"],
                                             reported: ["lai_a", "lai_c"], now: now),
                       .init(ended: ["lai_b"]))
    }

    func testDecodesRequestedAt() throws {
        let json = #"{"id": "lai_1", "device": "dev_me", "chain": 0, "state": "active", "requested_at": "2026-12-01T10:00:00.123456789Z"}"#
        let i = try JSON.decoder.decode(LiveInstance.self, from: Data(json.utf8))
        XCTAssertNotNil(i.requestedAt)
        let bad = #"{"id": "lai_1", "device": "dev_me", "chain": 0, "state": "active", "requested_at": ""}"#
        XCTAssertNil(try JSON.decoder.decode(LiveInstance.self, from: Data(bad.utf8)).requestedAt)
    }
}
