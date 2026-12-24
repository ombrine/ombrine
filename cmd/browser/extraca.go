package main

import (
	"io"
	"os"

	"browser/netload"
)

// loadExtraCA reads the -extra-ca PEM bundle and adds its certificates
// to the trusted roots of every loader of the run (netload/trust.go: on
// top of the system roots, never instead of them).
func loadExtraCA(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, netload.MaxExtraRootsPEM+1))
	if err != nil {
		return err
	}
	certs, err := netload.ParsePEMCertificates(data)
	if err != nil {
		return err
	}
	netload.SetProcessExtraRoots(certs)
	for _, c := range certs {
		warnf("trusting %q (SHA-256 %s) for this run\n", c.Subject.CommonName, netload.CertFingerprint(c))
	}
	return nil
}
