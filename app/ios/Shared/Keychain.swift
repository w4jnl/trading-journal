// The API key and the server's address live in the keychain, in the access group the app shares
// with its extensions (the first of keychain-access-groups in every entitlements file, so items
// go there without naming it): the notification card and the widgets read them. Everything else
// the app remembers is a preference.
import Foundation
import Security

enum Keychain {
    static let service = "nl.w4j.tradingjournal"

    static func get(_ key: String) -> String? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: key,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var item: CFTypeRef?
        guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess, let data = item as? Data else { return nil }
        return String(data: data, encoding: .utf8)
    }

    /// Stores the value, or removes the item when it is empty.
    static func set(_ value: String, for key: String) {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: key,
        ]
        SecItemDelete(query as CFDictionary)
        guard !value.isEmpty else { return }
        var add = query
        add[kSecValueData as String] = Data(value.utf8)
        add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlock
        SecItemAdd(add as CFDictionary, nil)
    }

    /// "Hide amounts until unlocked", mirrored here for the two notification extensions: they are
    /// signed with the keychain group only and cannot read the App Group's copy.
    static var hidesAmounts: Bool {
        get { get("hideAmounts") == "1" }
        set { set(newValue ? "1" : "", for: "hideAmounts") }
    }
}
