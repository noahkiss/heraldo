import Foundation

/// An error from the heraldo API, or from talking to it.
public enum HeraldoError: Error, Equatable, LocalizedError {
    case notConfigured(String)
    case badURL(String)
    case http(status: Int, message: String)
    case badAnswer(String)
    /// The server is too old for a feature, such as views.
    case unsupported(String)

    public var errorDescription: String? {
        switch self {
        case .notConfigured(let what): return "\(what) is not set."
        case .badURL(let url): return "Not a server URL: \(url)"
        case .http(let status, let message): return "HTTP \(status): \(message)"
        case .badAnswer(let what): return "Unexpected answer: \(what)"
        case .unsupported(let what): return "The server does not support \(what)."
        }
    }

    /// The HTTP status, when the server answered.
    public var status: Int? {
        if case .http(let status, _) = self { return status }
        return nil
    }
}

/// The query of `GET /v1/events`. Nil fields are left out.
public struct EventQuery: Hashable, Sendable {
    public enum Order: String, Sendable { case asc, desc }

    public var after: String?
    public var before: String?
    public var order: Order?
    public var limit: Int?
    public var source: String?
    public var kind: String?
    public var key: String?
    public var q: String?
    /// Keeps events whose `hold.state` is this, such as held.
    public var hold: String?
    /// Keeps events of these projects; `noProject` keeps the ones with none.
    public var project: [String]?
    /// `exclude` leaves routine events out, `only` keeps only them. A server
    /// before the filter ignores it; `HeraldoClient.listEvents` then drops
    /// the rows itself.
    public var routine: Routine?
    /// A saved view's id or name: the server applies its filter, and the
    /// other fields set here override the view's field of the same name.
    public var view: String?
    /// `exclude` leaves out the events a delivery setting filed for the
    /// digest or dropped, `only` keeps only them. A server before the
    /// filter ignores it; `HeraldoClient.listEvents` then drops the rows
    /// itself.
    public var hidden: Hidden?

    public enum Routine: String, Sendable { case exclude, only }
    public enum Hidden: String, Sendable { case exclude, only }

    public init(after: String? = nil, before: String? = nil, order: Order? = nil, limit: Int? = nil,
                source: String? = nil, kind: String? = nil, key: String? = nil, q: String? = nil,
                hold: String? = nil, project: [String]? = nil, routine: Routine? = nil,
                view: String? = nil, hidden: Hidden? = nil) {
        self.after = after
        self.before = before
        self.order = order
        self.limit = limit
        self.source = source
        self.kind = kind
        self.key = key
        self.q = q
        self.hold = hold
        self.project = project
        self.routine = routine
        self.view = view
        self.hidden = hidden
    }

    var items: [URLQueryItem] {
        let pairs: [(String, String?)] = [
            ("after", after), ("before", before), ("order", order?.rawValue),
            ("limit", limit.map(String.init)), ("source", source), ("kind", kind),
            ("key", key), ("q", q), ("hold", hold), ("routine", routine?.rawValue),
            ("view", view), ("hidden", hidden?.rawValue),
        ]
        let items = pairs.compactMap { name, value -> URLQueryItem? in
            guard let value, !value.isEmpty else { return nil }
            return URLQueryItem(name: name, value: value)
        }
        return items + (project ?? []).map { URLQueryItem(name: "project", value: $0) }
    }
}

/// The heraldo read and write API. It holds a token pair, like the CLI: the
/// read token for history, cursors and devices, the write token for posting
/// events (Ack, Send event).
public struct HeraldoClient: Sendable {
    public var baseURL: URL
    public var readToken: String
    public var writeToken: String?
    /// The admin token, for server settings; nil leaves them read-only.
    public var adminToken: String?
    public var session: URLSession

    public init(baseURL: URL, readToken: String, writeToken: String? = nil, adminToken: String? = nil,
                session: URLSession = .shared) {
        self.baseURL = baseURL
        self.readToken = readToken
        self.writeToken = writeToken
        self.adminToken = adminToken
        self.session = session
    }

    /// A client from the stored settings, or an error naming what is missing.
    public init(credentials: Credentials, session: URLSession = .shared) throws {
        guard let raw = credentials.serverURL?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else {
            throw HeraldoError.notConfigured("The server URL")
        }
        guard let url = URL(string: raw), let scheme = url.scheme?.lowercased(),
              scheme == "http" || scheme == "https", url.host != nil else {
            throw HeraldoError.badURL(raw)
        }
        guard let read = credentials.readToken, !read.isEmpty else {
            throw HeraldoError.notConfigured("The read token")
        }
        let write = credentials.writeToken.flatMap { $0.isEmpty ? nil : $0 }
        let admin = credentials.adminToken.flatMap { $0.isEmpty ? nil : $0 }
        self.init(baseURL: url, readToken: read, writeToken: write, adminToken: admin, session: session)
    }

    // MARK: Events

    public func listEvents(_ query: EventQuery = EventQuery()) async throws -> EventPage {
        let (page, response): (EventPage, HTTPURLResponse?) = try await getWithResponse("v1/events", query: query.items)
        // A server before views ignores the parameter and lists everything.
        if query.view != nil, response?.value(forHTTPHeaderField: "Heraldo-View") == nil {
            throw HeraldoError.unsupported("views")
        }
        // A server before a filter ignored it. The page may come up short;
        // its next_cursor still continues it.
        var p = page
        if let routine = query.routine,
           response?.value(forHTTPHeaderField: "Heraldo-Routine") != routine.rawValue {
            p.fetched = p.fetched ?? page.events.count
            p.events = p.events.filter { $0.isRoutine == (routine == .only) }
        }
        if let hidden = query.hidden,
           response?.value(forHTTPHeaderField: "Heraldo-Hidden") != hidden.rawValue {
            p.fetched = p.fetched ?? page.events.count
            p.events = p.events.filter { $0.isHidden == (hidden == .only) }
        }
        return p
    }

    /// The projects the server's events name. A server before projects
    /// answers 404, and this returns nil.
    public func projects() async throws -> ProjectList? {
        do {
            let list: ProjectList = try await get("v1/projects")
            return list
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    public func event(id: String) async throws -> Event {
        try await get("v1/events/\(escape(id))")
    }

    /// The push trace of one event. A server before 0.7 answers 404.
    public func why(id: String) async throws -> PushTrace {
        try await get("v1/events/\(escape(id))/why")
    }

    public func state() async throws -> ServerState {
        try await get("v1/state")
    }

    public func health() async throws -> Health {
        try await send(request("healthz", method: "GET", token: nil))
    }

    /// Posts an event with the write token.
    @discardableResult
    public func post(_ input: EventInput) async throws -> Event {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/events", method: "POST", token: writeToken)
        r.httpBody = try JSONEncoder().encode(input)
        return try await send(r)
    }

    /// Proves the write token without storing anything. It posts an empty
    /// object: the server checks the token first (401 unknown, 403 wrong
    /// scope), then refuses the body with 400 before it stores anything.
    public func checkWriteToken() async throws {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/events", method: "POST", token: writeToken)
        r.httpBody = Data("{}".utf8)
        do {
            let _: Event = try await send(r)
        } catch let e as HeraldoError where e.status == 400 {
            return
        }
        throw HeraldoError.badAnswer("the server stored an empty event")
    }

    /// Acknowledges an open incident: an incident event with action ack and
    /// the incident's source and key, as `heraldo ack` posts it.
    @discardableResult
    public func ack(_ incident: Event, source: String) async throws -> Event {
        guard let key = incident.key, !key.isEmpty else {
            throw HeraldoError.badAnswer("the incident has no key")
        }
        let title = String("Acknowledged: \(incident.title ?? key)".prefix(256))
        return try await post(EventInput(source: source, kind: "incident", key: key, action: "ack",
                                         host: incident.host, title: title, level: Level.passive.rawValue))
    }

    /// The cursor of the newest event, or nil when the server has none.
    public func headCursor() async throws -> String? {
        try await listEvents(EventQuery(order: .desc, limit: 1)).nextCursor
    }

    // MARK: Check-ins

    /// Every check, in key order, or nil from a server before check-ins.
    public func checks() async throws -> [Check]? {
        do {
            let list: CheckList = try await get("v1/checkins")
            return list.checkins
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Pauses or resumes a check with the write token.
    @discardableResult
    public func setPaused(_ key: String, _ paused: Bool) async throws -> Check {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        return try await send(request("v1/checkins/\(escape(key))/\(paused ? "pause" : "resume")", method: "POST", token: writeToken))
    }

    // MARK: Read cursors

    /// The read cursor called `name`, or nil when it does not exist yet.
    public func cursor(_ name: String) async throws -> ReadCursor? {
        do {
            return try await get("v1/cursors/\(escape(name))")
        } catch let e as HeraldoError where e.status == 404 {
            return nil
        }
    }

    /// Moves the read cursor forward. The answer is the stored cursor, which
    /// stays put when `cursor` is at or before it.
    @discardableResult
    public func moveCursor(_ name: String, to cursor: String) async throws -> ReadCursor {
        var r = request("v1/cursors/\(escape(name))", method: "PUT", token: readToken)
        r.httpBody = try JSONEncoder().encode(ReadCursor(cursor: cursor))
        return try await send(r)
    }

    // MARK: Devices

    public func register(_ registration: DeviceRegistration) async throws -> Device {
        try await sendDevice(registration) { self.request("v1/devices", method: "POST", token: self.readToken) }
    }

    public func updateDevice(id: String, _ registration: DeviceRegistration) async throws -> Device {
        try await sendDevice(registration) {
            self.request("v1/devices/\(self.escape(id))", method: "PUT", token: self.readToken)
        }
    }

    /// Sends a registration. A server before build_date refuses the field
    /// with 400; then it sends the registration again without it.
    private func sendDevice(_ registration: DeviceRegistration,
                            _ make: () -> URLRequest) async throws -> Device {
        var r = make()
        r.httpBody = try JSONEncoder().encode(registration)
        do {
            return try await send(r)
        } catch let HeraldoError.http(status, message) where status == 400 && registration.buildDate != nil
            && message.contains("build_date") {
            var without = registration
            without.buildDate = nil
            var again = make()
            again.httpBody = try JSONEncoder().encode(without)
            return try await send(again)
        }
    }

    // MARK: Server settings

    /// Every server setting, with the read token. A server before settings
    /// answers 404, and this returns nil.
    public func settings() async throws -> [ServerSetting]? {
        do {
            let list: ServerSettingList = try await get("v1/settings")
            return list.settings
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Stores one server setting, with the admin token. The answer is the
    /// setting after the write; a key a flag or env var sets answers 409.
    @discardableResult
    public func putSetting(_ key: String, _ value: SettingValue) async throws -> ServerSetting {
        guard let adminToken else { throw HeraldoError.notConfigured("The admin token") }
        var r = request("v1/settings/\(escape(key))", method: "PUT", token: adminToken)
        r.httpBody = try JSONEncoder().encode(SettingInput(value: value))
        return try await send(r)
    }

    // MARK: Delivery settings

    /// The delivery settings by position, with `delivery.enabled`. Nil
    /// from a server before delivery settings.
    public func deliverySettings() async throws -> DeliverySettingList? {
        do {
            let list: DeliverySettingList = try await get("v1/delivery")
            return list
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    public func deliverySetting(id: String) async throws -> DeliverySetting {
        try await send(request(components: ["v1", "delivery", id], method: "GET", token: readToken))
    }

    /// Adds a row with the admin token. A standby answers 409.
    @discardableResult
    public func createDeliverySetting(_ input: DeliverySettingInput) async throws -> DeliverySetting {
        guard let adminToken else { throw HeraldoError.notConfigured("The admin token") }
        var r = request("v1/delivery", method: "POST", token: adminToken)
        r.httpBody = try JSON.encoder.encode(input.normalized)
        return try await send(r)
    }

    /// Replaces every field of a row with the admin token.
    @discardableResult
    public func updateDeliverySetting(id: String, _ input: DeliverySettingInput) async throws -> DeliverySetting {
        guard let adminToken else { throw HeraldoError.notConfigured("The admin token") }
        var r = request(components: ["v1", "delivery", id], method: "PUT", token: adminToken)
        r.httpBody = try JSON.encoder.encode(input.normalized)
        return try await send(r)
    }

    /// Deletes a row with the admin token.
    public func deleteDeliverySetting(id: String) async throws {
        guard let adminToken else { throw HeraldoError.notConfigured("The admin token") }
        let (data, response) = try await session.data(for: request(components: ["v1", "delivery", id],
                                                                   method: "DELETE", token: adminToken))
        try check(data, response)
    }

    /// What proposed rows would change over the stored events, with the
    /// read token. It stores nothing.
    public func previewDelivery(_ input: DeliveryPreviewInput) async throws -> DeliveryPreview {
        var r = request("v1/delivery/preview", method: "POST", token: readToken)
        var body = input
        body.settings = input.settings.map(\.normalized)
        r.httpBody = try JSON.encoder.encode(body)
        return try await send(r)
    }

    /// Every source, new ones first, with its badge counts. Nil from a
    /// server before delivery settings.
    public func sources() async throws -> [Source]? {
        do {
            let list: SourceList = try await get("v1/sources")
            return list.sources
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Marks a new source reviewed, with the admin token.
    @discardableResult
    public func reviewSource(_ source: String) async throws -> Source {
        guard let adminToken else { throw HeraldoError.notConfigured("The admin token") }
        return try await send(request(components: ["v1", "sources", source, "review"], method: "POST", token: adminToken))
    }

    // MARK: Mutes

    /// Holds back pushes of a source, a key or both, with the write token.
    @discardableResult
    public func mute(_ input: MuteInput) async throws -> Mute {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/mutes", method: "POST", token: writeToken)
        r.httpBody = try JSONEncoder().encode(input)
        return try await send(r)
    }

    /// The mutes in force, soonest to end first, with the write token.
    public func mutes() async throws -> [Mute] {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        let list: MuteList = try await send(request("v1/mutes", method: "GET", token: writeToken))
        return list.mutes
    }

    /// Ends a mute now, with the write token.
    @discardableResult
    public func endMute(id: String) async throws -> Mute {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        return try await send(request("v1/mutes/\(escape(id))", method: "DELETE", token: writeToken))
    }

    // MARK: Icons

    /// The registry icon called `name`: its image data and MIME type.
    public func icon(name: String) async throws -> (data: Data, mimeType: String?) {
        let (data, response) = try await session.data(for: request("v1/icons/\(escape(name))", method: "GET", token: readToken))
        guard let http = response as? HTTPURLResponse else { throw HeraldoError.badAnswer("not HTTP") }
        guard (200..<300).contains(http.statusCode), !data.isEmpty else {
            throw HeraldoError.http(status: http.statusCode, message: HTTPURLResponse.localizedString(forStatusCode: http.statusCode))
        }
        return (data, http.mimeType)
    }

    // MARK: Attachments

    /// An attachment's bytes and MIME type.
    public func attachment(id: String) async throws -> (data: Data, mimeType: String?) {
        let (data, response) = try await session.data(for: request("v1/attachments/\(escape(id))", method: "GET", token: readToken))
        guard let http = response as? HTTPURLResponse else { throw HeraldoError.badAnswer("not HTTP") }
        guard (200..<300).contains(http.statusCode) else {
            throw HeraldoError.http(status: http.statusCode, message: HTTPURLResponse.localizedString(forStatusCode: http.statusCode))
        }
        return (data, http.mimeType)
    }

    /// Stores one file with the write token, for an event's `attachments`.
    /// The server takes up to 5 MiB of `image/*`, `text/plain`,
    /// `application/pdf` or `application/json`; the same bytes again return
    /// the first id. A standby answers 503.
    public func upload(_ data: Data, contentType: String) async throws -> AttachmentUpload {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/attachments", method: "POST", token: writeToken)
        r.timeoutInterval = 120
        r.setValue(contentType, forHTTPHeaderField: "Content-Type")
        r.httpBody = data
        return try await send(r)
    }

    // MARK: Live Activities

    /// The activity on a progress key, with its instances.
    public func activity(key: String) async throws -> LiveActivityInfo {
        // request() appends each path segment and encodes it, so the key's
        // slashes stay path separators, as the server's route expects.
        try await get("v1/activities/\(key)")
    }

    /// The activities that have not ended, in key order. Nil from a server
    /// before Live Activities.
    public func activities() async throws -> [ActivitySummary]? {
        do {
            let list: ActivityList = try await get("v1/activities")
            return list.activities
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    // MARK: Hold

    /// The hold's open entries. It reads with `peek=1`, so it is not a
    /// triage poll and leaves the dead-man alone. Nil from a server before
    /// the hold.
    public func heldEntries() async throws -> HoldQueue? {
        do {
            let q: HoldQueue = try await get("v1/hold", query: [URLQueryItem(name: "state", value: "pending"),
                                                               URLQueryItem(name: "peek", value: "1")])
            return q
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Reports an activity's update token, or that it was dismissed or ended.
    @discardableResult
    public func reportInstance(id: String, _ report: InstanceReport) async throws -> LiveInstance {
        var r = request("v1/activity-instances/\(escape(id))", method: "PUT", token: readToken)
        r.httpBody = try JSONEncoder().encode(report)
        return try await send(r)
    }

    // MARK: Views

    /// The saved views, by position then name. Nil from a server before views.
    public func views() async throws -> [SavedView]? {
        do {
            let list: ViewList = try await get("v1/views")
            return list.views
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// One view, by id or exact name.
    public func view(id: String) async throws -> SavedView {
        try await get("v1/views/\(escape(id))")
    }

    /// Stores a new view with the write token.
    @discardableResult
    public func createView(_ input: ViewInput) async throws -> SavedView {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/views", method: "POST", token: writeToken)
        r.httpBody = try JSON.encoder.encode(input)
        return try await send(r)
    }

    /// Replaces a view with the write token.
    @discardableResult
    public func updateView(id: String, _ input: ViewInput) async throws -> SavedView {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/views/\(escape(id))", method: "PUT", token: writeToken)
        r.httpBody = try JSON.encoder.encode(input)
        return try await send(r)
    }

    /// Deletes a view with the write token.
    public func deleteView(id: String) async throws {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        let (data, response) = try await session.data(for: request("v1/views/\(escape(id))", method: "DELETE", token: writeToken))
        try check(data, response)
    }

    // MARK: Assistant

    /// The server's LLM assistant. Nil from a server before 0.8.
    public func llmStatus() async throws -> LLMStatus? {
        do {
            return try await get("v1/llm/status")
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Asks the assistant a question, with the read token. The model may
    /// take several rounds, so this waits up to six minutes. A 409 means
    /// the assistant is off.
    public func ask(_ input: AskInput) async throws -> AskAnswer {
        var r = request("v1/ask", method: "POST", token: readToken)
        r.timeoutInterval = 360
        r.httpBody = try JSON.encoder.encode(input)
        return try await send(r)
    }

    /// The guidance lines, oldest first. Nil from a server before 0.8.
    public func guidance() async throws -> [Guidance]? {
        do {
            let list: GuidanceList = try await get("v1/guidance")
            return list.guidance
        } catch let e as HeraldoError where e.status == 404 || e.status == 405 {
            return nil
        }
    }

    /// Adds a guidance line with the write token.
    @discardableResult
    public func addGuidance(_ input: GuidanceInput) async throws -> Guidance {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/guidance", method: "POST", token: writeToken)
        r.httpBody = try JSON.encoder.encode(input)
        return try await send(r)
    }

    /// Changes a guidance line with the write token.
    @discardableResult
    public func updateGuidance(id: String, _ patch: GuidancePatch) async throws -> Guidance {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        var r = request("v1/guidance/\(escape(id))", method: "PUT", token: writeToken)
        r.httpBody = try JSON.encoder.encode(patch)
        return try await send(r)
    }

    /// Deletes a guidance line with the write token.
    public func deleteGuidance(id: String) async throws {
        guard let writeToken else { throw HeraldoError.notConfigured("The write token") }
        let (data, response) = try await session.data(for: request("v1/guidance/\(escape(id))", method: "DELETE", token: writeToken))
        try check(data, response)
    }

    // MARK: Plumbing


    private func escape(_ s: String) -> String {
        s.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? s
    }

    func request(_ path: String, method: String, token: String?, query: [URLQueryItem] = []) -> URLRequest {
        var url = baseURL
        for part in path.split(separator: "/") {
            url.append(path: String(part), directoryHint: .notDirectory)
        }
        return request(url: url, method: method, token: token, query: query)
    }

    /// A request whose path segments are raw values, each encoded once,
    /// slashes and percent signs included: a source name may hold either.
    func request(components: [String], method: String, token: String?) -> URLRequest {
        var url = baseURL
        for part in components {
            url.append(component: part, directoryHint: .notDirectory)
        }
        return request(url: url, method: method, token: token)
    }

    private func request(url: URL, method: String, token: String?, query: [URLQueryItem] = []) -> URLRequest {
        var url = url
        if !query.isEmpty, var c = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            c.queryItems = query
            url = c.url ?? url
        }
        var r = URLRequest(url: url, timeoutInterval: 30)
        r.httpMethod = method
        r.setValue("application/json", forHTTPHeaderField: "Accept")
        if method != "GET" { r.setValue("application/json", forHTTPHeaderField: "Content-Type") }
        if let token { r.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        return r
    }

    private func get<T: Decodable>(_ path: String, query: [URLQueryItem] = []) async throws -> T {
        try await send(request(path, method: "GET", token: readToken, query: query))
    }

    private func getWithResponse<T: Decodable>(_ path: String, query: [URLQueryItem] = []) async throws -> (T, HTTPURLResponse?) {
        try await sendWithResponse(request(path, method: "GET", token: readToken, query: query))
    }

    func send<T: Decodable>(_ r: URLRequest) async throws -> T {
        try await sendWithResponse(r).0
    }

    private func sendWithResponse<T: Decodable>(_ r: URLRequest) async throws -> (T, HTTPURLResponse?) {
        let (data, response) = try await session.data(for: r)
        let http = try check(data, response)
        do {
            return (try JSON.decoder.decode(T.self, from: data), http)
        } catch {
            throw HeraldoError.badAnswer("\(T.self): \(error)")
        }
    }

    /// The HTTP answer, or the error of a non-2xx status.
    @discardableResult
    private func check(_ data: Data, _ response: URLResponse) throws -> HTTPURLResponse {
        guard let http = response as? HTTPURLResponse else { throw HeraldoError.badAnswer("not HTTP") }
        guard (200..<300).contains(http.statusCode) else {
            let message = (try? JSONDecoder().decode(ErrorBody.self, from: data).error)
                ?? HTTPURLResponse.localizedString(forStatusCode: http.statusCode)
            throw HeraldoError.http(status: http.statusCode, message: message)
        }
        return http
    }

    private struct ErrorBody: Decodable { var error: String }
}

/// JSON coding with the server's RFC 3339 dates, with or without fractions.
public enum JSON {
    public static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { decoder in
            let s = try decoder.singleValueContainer().decode(String.self)
            if let date = parseDate(s) { return date }
            throw DecodingError.dataCorrupted(.init(codingPath: decoder.codingPath, debugDescription: "bad date \(s)"))
        }
        return d
    }()

    public static let encoder: JSONEncoder = {
        let e = JSONEncoder()
        e.dateEncodingStrategy = .custom { date, encoder in
            var c = encoder.singleValueContainer()
            try c.encode(formatDate(date))
        }
        e.outputFormatting = [.sortedKeys]
        return e
    }()

    public static func parseDate(_ s: String) -> Date? {
        if let d = try? Date(s, strategy: .iso8601.year().month().day().time(includingFractionalSeconds: true).timeZone(separator: .omitted)) {
            return d
        }
        if let d = try? Date(s, strategy: .iso8601) { return d }
        return fractional.date(from: s)
    }

    public static func formatDate(_ d: Date) -> String {
        fractional.string(from: d)
    }

    /// One shared formatter: making one per date cost most of a sync's CPU.
    /// ISO8601DateFormatter is thread-safe.
    nonisolated(unsafe) private static let fractional: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
}
