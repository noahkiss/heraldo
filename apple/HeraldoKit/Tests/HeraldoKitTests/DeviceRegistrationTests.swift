import XCTest
@testable import HeraldoKit

/// The registration against a server that refuses build_date.
final class DeviceRegistrationTests: XCTestCase {
    override func tearDown() {
        OldServerStub.bodies = []
        super.tearDown()
    }

    func testOldServerGetsTheRegistrationWithoutBuildDate() async throws {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [OldServerStub.self]
        let client = HeraldoClient(baseURL: URL(string: "https://heraldo.example")!, readToken: "r",
                                   session: URLSession(configuration: config))
        let reg = DeviceRegistration(token: "ab12", environment: .production, topic: "com.example.app",
                                     name: "Phone", platform: "iOS", appVersion: "1.0 (202611261949)",
                                     permissions: nil, buildDate: "2026-11-26T19:49:00Z")
        let dev = try await client.register(reg)
        XCTAssertEqual(dev.id, "dev_01")
        XCTAssertEqual(OldServerStub.bodies.count, 2)
        XCTAssertTrue(OldServerStub.bodies[0].contains("build_date"))
        XCTAssertFalse(OldServerStub.bodies[1].contains("build_date"))
        XCTAssertTrue(OldServerStub.bodies[1].contains("app_version"))

        // Another 400 is not retried.
        var bad = reg
        bad.token = "refuse"
        await XCTAssertThrowsErrorAsync(try await client.updateDevice(id: "dev_01", bad))
        XCTAssertEqual(OldServerStub.bodies.count, 3)
    }
}

private func XCTAssertThrowsErrorAsync(_ body: @autoclosure () async throws -> some Any,
                                       file: StaticString = #filePath, line: UInt = #line) async {
    do {
        _ = try await body()
        XCTFail("no error", file: file, line: line)
    } catch {}
}

/// A server before build_date: it refuses the field, as its strict decoder
/// does, and a token "refuse" with another 400.
private final class OldServerStub: URLProtocol {
    nonisolated(unsafe) static var bodies: [String] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let data = request.httpBody ?? request.httpBodyStream.map(Self.read) ?? Data()
        let body = String(decoding: data, as: UTF8.self)
        Self.bodies.append(body)
        let (status, answer): (Int, String)
        if body.contains("refuse") {
            (status, answer) = (400, #"{"error":"token: want 32 to 200 hex characters"}"#)
        } else if body.contains("build_date") {
            (status, answer) = (400, #"{"error":"want a DeviceRegistration: json: unknown field \"build_date\""}"#)
        } else {
            (status, answer) = (201, #"{"id":"dev_01","environment":"production","topic":"com.example.app","token_suffix":"ab12","active":true,"permissions":{}}"#)
        }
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
