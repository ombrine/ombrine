import Foundation
import Security
import CryptoKit

/// Wraps and unwraps the browser password vault's data key using an AES-256-GCM
/// master key stored in the iOS Keychain (REQ_PROTECT = 4, REQ_UNPROTECT = 5).
///
/// Blob layout (same as Android's Keystore wrapper):
///   version byte (0x01) || 12-byte random nonce || ciphertext || 16-byte GCM tag
/// The vault id UTF-8 bytes are authenticated as associated data (AAD).
enum KeychainVault {
    static let blobVersion: UInt8 = 1
    static let nonceSize = 12
    static let tagSize = 16
    static let maxIDLen = 64
    static let maxDataLen = 8192

    private static let service = "org.ombrine.browser.vault"
    private static let account = "ombrine-vault-v1"

    enum VaultError: Error, Equatable {
        case badRequest
        case notFound
        case invalidBlob
        case keychain(OSStatus)
        case cryptoFailure
    }

    static func protect(id: String, keyData: Data) throws -> Data {
        try validate(id: id, data: keyData)
        let master = try loadOrCreateMasterKey(createIfMissing: true)
        return try seal(data: keyData, aad: Data(id.utf8), key: master)
    }

    static func unprotect(id: String, blob: Data) throws -> Data {
        try validate(id: id, data: blob)
        let master = try loadOrCreateMasterKey(createIfMissing: false)
        return try open(blob: blob, aad: Data(id.utf8), key: master)
    }

    // Pure crypto helpers exposed for unit testing without Keychain entitlements.
    static func seal(data: Data, aad: Data, key: SymmetricKey) throws -> Data {
        let nonce = AES.GCM.Nonce()
        let sealed = try AES.GCM.seal(data, using: key, nonce: nonce, authenticating: aad)
        var out = Data(capacity: 1 + nonceSize + sealed.ciphertext.count + tagSize)
        out.append(blobVersion)
        out.append(contentsOf: nonce)
        out.append(sealed.ciphertext)
        out.append(sealed.tag)
        return out
    }

    static func open(blob: Data, aad: Data, key: SymmetricKey) throws -> Data {
        guard blob.count >= 1 + nonceSize + tagSize, blob[blob.startIndex] == blobVersion else {
            throw VaultError.invalidBlob
        }
        let nStart = blob.index(blob.startIndex, offsetBy: 1)
        let cStart = blob.index(nStart, offsetBy: nonceSize)
        let tStart = blob.index(blob.endIndex, offsetBy: -tagSize)
        guard cStart <= tStart else { throw VaultError.invalidBlob }
        do {
            let nonce = try AES.GCM.Nonce(data: blob[nStart..<cStart])
            let box = try AES.GCM.SealedBox(nonce: nonce, ciphertext: blob[cStart..<tStart], tag: blob[tStart..<blob.endIndex])
            return try AES.GCM.open(box, using: key, authenticating: aad)
        } catch {
            throw VaultError.cryptoFailure
        }
    }

    private static func validate(id: String, data: Data) throws {
        guard !id.isEmpty, id.utf8.count <= maxIDLen, !data.isEmpty, data.count <= maxDataLen else {
            throw VaultError.badRequest
        }
    }

    private static func loadOrCreateMasterKey(createIfMissing: Bool) throws -> SymmetricKey {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var result: AnyObject?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        if status == errSecSuccess, let keyBytes = result as? Data, keyBytes.count == 32 {
            return SymmetricKey(data: keyBytes)
        }
        if status != errSecItemNotFound {
            throw VaultError.keychain(status)
        }
        guard createIfMissing else {
            throw VaultError.notFound
        }

        let newKey = SymmetricKey(size: .bits256)
        let keyData = newKey.withUnsafeBytes { Data($0) }
        let add: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecValueData as String: keyData,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        let addStatus = SecItemAdd(add as CFDictionary, nil)
        if addStatus == errSecDuplicateItem {
            // Lost a race with another call: re-read.
            var retry: AnyObject?
            let rs = SecItemCopyMatching(query as CFDictionary, &retry)
            if rs == errSecSuccess, let bytes = retry as? Data, bytes.count == 32 {
                return SymmetricKey(data: bytes)
            }
            throw VaultError.keychain(rs)
        }
        guard addStatus == errSecSuccess else {
            throw VaultError.keychain(addStatus)
        }
        return newKey
    }
}
