# Real public CRL test fixtures

Small public Certificate Revocation Lists captured on 2026-12-24 from
URLs disclosed in CCADB (`AllCertificateRecordsCSVFormatV5`), together
with their issuer certificates from CCADB (`AllCertificatePEMsCSVFormat`),
for parser regression and differential testing in `crlparse_test.go`:

- `root_01.crl` / `root_01_issuer.pem`: Krajowa Izba Rozliczeniowa S.A. (KIR),
  SZAFIR ROOT CA2 — `http://cdp.elektronicznypodpis.pl/root_ca2.crl`
- `root_02.crl` / `root_02_issuer.pem`: Disig, a.s., CA Disig Root R2 —
  `http://cdp1.disig.sk/rootcar2/crl/rootcar2.crl`
- `leaf_01.crl` / `leaf_01_issuer.pem`: DigiCert, Trust Provider B.V. TLS
  RSA CA G1 — `http://cdpd.digitalcertvalidation.com/TrustProviderBVTLSRSACAG1-1.crl`
- `leaf_02.crl` / `leaf_02_issuer.pem`: Asseco Data Systems S.A., Certum DV
  TLS G2 E39 CA — `http://certumdvtlsg2e39ca.crl.certum.pl/certumdvtlsg2e39ca.crl`
