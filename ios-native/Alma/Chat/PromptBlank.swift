import UIKit

/// A blank in a saved prompt, to fill in when it is used:
/// "清理 {{branch name}} 分支". The desktop's rule (cmpPromptSlotAt).
enum PromptBlank {
    private static let blankRe = try! NSRegularExpression(pattern: #"\{\{[^{}\n]{1,80}\}\}"#)

    /// The first blank of the prompt just put into `text`, in the UTF-16
    /// units a text view selects by. The prompt is looked for from the end:
    /// a blank typed before it isn't its own.
    static func first(of prompt: String, in text: String) -> NSRange? {
        let body = prompt.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty, blankRe.firstMatch(in: body, range: NSRange(location: 0, length: body.utf16.count)) != nil else { return nil }
        let ns = text as NSString
        let at = ns.range(of: body, options: [.backwards, .literal])
        guard at.location != NSNotFound else { return nil }
        return blankRe.firstMatch(in: text, range: NSRange(location: at.location, length: ns.length - at.location))?.range
    }
}

extension PromptInfo {
    /// Something in it is still to be filled in: picked, it waits in the
    /// field rather than being sent.
    var hasBlank: Bool { PromptBlank.first(of: content, in: content) != nil }
}

/// A selection asked of a composer's field along with the text it is for.
struct FieldSelection: Equatable {
    let id = UUID()
    let text: String
    let range: NSRange

    init(text: String, range: NSRange) {
        self.text = text
        self.range = range
    }

    /// The first blank of a prompt just put into `text`; nil without one.
    init?(blankOf prompt: String, in text: String) {
        guard let range = PromptBlank.first(of: prompt, in: text) else { return nil }
        self.init(text: text, range: range)
    }
}

/// Makes a `FieldSelection` in a field once. Setting a text view's text puts
/// the caret at its end, and the text can land an update later than the
/// request (TypedText), so it waits for its own text; an update after that
/// must not take the caret back from where the reader has moved it.
@MainActor
final class FieldSelector {
    private var done: UUID?

    init(_ selection: FieldSelection?) { done = selection?.id }

    func apply(_ selection: FieldSelection?, to view: UITextView) {
        guard let selection, selection.id != done, view.text == selection.text else { return }
        done = selection.id
        // After the focus asked for in the same update, which is a turn
        // late too.
        DispatchQueue.main.async { [weak view] in
            guard let view, view.text == selection.text, NSMaxRange(selection.range) <= view.textStorage.length else { return }
            view.selectedRange = selection.range
            view.scrollRangeToVisible(selection.range)
        }
    }

    /// Something was typed: a selection still waiting is out of date.
    func drop(_ selection: FieldSelection?) { done = selection?.id ?? done }
}
