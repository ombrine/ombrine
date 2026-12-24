# webauthn TODO

Passkeys work with the platform software authenticator (credentials in the
profile vault). Not done yet:

1. **USB security keys (CTAP2 over HID).** Needs a HID backend per OS
   (hidraw on Linux, the HID APIs on Windows/macOS, all without cgo), the
   CTAPHID framing (init/cont packets, channel allocation, keepalive,
   cancel), authenticatorGetInfo / MakeCredential / GetAssertion /
   ClientPIN (PIN protocol 2) / credential management messages, and a key
   picker in the prompt. webauthn/cbor already decodes hostile CTAP2
   replies with limits; ParseAuthData and ParseAttestationObject accept
   packed/fido-u2f/tpm statements but do not verify them (the client
   passes them through, attestation stays "none" unless the user agrees).
2. **Hybrid transport (caBLE: phone as authenticator).** QR code, BLE
   advertisement, tunnel service (a cloud relay: opt-in only, nothing
   phones home by default).
3. **OS user verification** instead of only the primary password: Windows
   Hello (UserConsentVerifier, WinRT), macOS LocalAuthentication
   (LAContext evaluatePolicy through platform/darwin), Linux
   (polkit/fprintd over D-Bus). Today a vault without a primary password
   cannot verify (UV=0, "required" fails).
4. **Related origin requests** (.well-known/webauthn): a fetch of the
   claimed RP ID's list when the suffix check fails.
5. **Conditional create** (passkey upgrade after a password autofill) and
   the **PRF** and **largeBlob** extensions; `hints` are ignored.
6. **Passkey export/import** (FIDO Credential Exchange Format) for the
   profile export; profile backups already carry them (BE=1, BS=0).
7. Conditional mediation lists passkeys only in top-level documents.
8. A field marked only `autocomplete="webauthn"` (not a user name or
   password field) gets no "unlock" row while a primary-password vault is
   locked, so conditional mediation shows nothing there until the vault is
   unlocked (engine afRows/pkRows; low impact: modal get still works).
9. The **appid** extension output is always false (no U2F-scoped
   credentials) and the AppID is not checked against the caller's origin
   (FIDO facet rules); getClientCapabilities reports
   `extension:appid: false` until it is.
