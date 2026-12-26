import XCTest
@testable import Alma

@MainActor
final class ArchivePickedTests: XCTestCase {
    private func chat(_ id: String, _ meta: String = "{}", gen: Bool = false) -> ChatThread {
        ChatThread(JSONValue.parse(#"{"id":"\#(id)","title":"\#(id)","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z","isGenerating":\#(gen),"metadata":\#(meta)}"#)!)!
    }
    func testArchivePicked() async {
        let tree = [chat("g", #"{"gtdStatus":"done","leadParentId":"k"}"#), chat("k", #"{"gtdStatus":"in_progress","leadParentId":"l"}"#), chat("l", #"{"gtdStatus":"todo"}"#)]
        XCTAssertEqual(AppModel.leadsFirst(tree, ["g", "l"]), ["l", "g"]); XCTAssertEqual(AppModel.leadsFirst(tree, ["g", "k", "l"]), ["l", "k", "g"])
        let backend = ArchiveBackend(refuses: "/api/threads/fail"); let app = AppModel(); app.useBackendForTesting(backend)
        app.seedThreadsForTesting(tree + [chat("loose"), chat("fail"), chat("old", #"{"gtdStatus":"archived","archivedFrom":"done"}"#), chat("busy", gen: true)])
        XCTAssertTrue(app.canArchive(chat("ok"))); XCTAssertFalse(app.canArchive(chat("old", #"{"gtdStatus":"archived"}"#))); XCTAssertFalse(app.canArchive(chat("busy", gen: true)))
        let done = await app.archiveThreads(["g", "l", "loose", "fail", "old", "busy"])
        XCTAssertEqual(Set(done.undo), ["l", "loose"]); XCTAssertEqual(done.count, 3); XCTAssertEqual(Set(backend.puts), ["/api/threads/l", "/api/threads/loose"])
        XCTAssertEqual(app.threads.first { $0.id == "fail" }?.gtdStatus, "inbox"); XCTAssertEqual(app.threads.first { $0.id == "busy" }?.gtdStatus, "inbox")
        for id in done.undo { await app.unarchiveThread(id) }
        for (id, was) in ["g": "done", "k": "in_progress", "l": "todo", "loose": "inbox", "old": "archived"] { XCTAssertEqual(app.threads.first { $0.id == id }?.gtdStatus, was, id) }
    }

    /// A Lead whose chats still work stays: the chats it leads would go with it.
    func testAWorkingLeadStays() async {
        let backend = ArchiveBackend(leads: #"{"leads":[{"ref":"alma:l","active":true,"counts":{"total":1,"working":1}},{"ref":"alma:idle","active":true,"counts":{"total":1}}]}"#)
        let app = AppModel(); app.useBackendForTesting(backend)
        app.seedThreadsForTesting([chat("l"), chat("idle")])
        await app.refreshActiveLeads()
        XCTAssertFalse(app.canArchive(chat("l"))); XCTAssertTrue(app.canArchive(chat("idle")))
        let done = await app.archiveThreads(["l", "idle"])
        XCTAssertEqual(done.undo, ["idle"]); XCTAssertEqual(backend.puts, ["/api/threads/idle"])
    }
}
private final class ArchiveBackend: Backend, @unchecked Sendable {
    private let lock = NSLock(); private var sent: [String] = []; private let refused: String?; private let leads: String?
    var puts: [String] { lock.withLock { sent } }; var displayName: String { "Test" }; var isEncrypted: Bool { false }
    init(refuses: String? = nil, leads: String? = nil) { refused = refuses; self.leads = leads }
    func request(_ m: String, _ p: String, headers: [String: String], body: Data?) async throws -> HTTPResponse {
        if m == "GET", p == "/api/lead/all", let leads { return HTTPResponse(status: 200, headers: ["content-type": "application/json"], body: Data(leads.utf8)) }
        guard m == "PUT", p != refused else { throw URLError(.timedOut) }; lock.withLock { sent.append(p) }
        return HTTPResponse(status: 200, headers: ["content-type": "application/json"], body: Data("{}".utf8))
    }
    func stream(_ m: String, _ p: String, headers: [String: String], body: Data?) async throws -> (RelayResponseHead, AsyncThrowingStream<Data, Error>) { throw URLError(.timedOut) }
    func socket(path: String) async throws -> any BackendSocket { throw URLError(.timedOut) }; func shutdown() async {}
}
