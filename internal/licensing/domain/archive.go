package domain

import (
	"archive/zip"
	"bytes"
	"fmt"
)

const (
	ClaimsFileName  = "claims.json"
	TenantsFileName = "tenants.json"
	LicenseFileName = "license.jwt"
)

type archiveFile struct {
	name    string
	content []byte
}

// buildArchive leaves out a file with no content: the license of our own SaaS has no tenants file.
func buildArchive(files ...archiveFile) ([]byte, error) {
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	for _, f := range files {
		if f.content == nil {
			continue
		}
		w, err := archive.Create(f.name)
		if err == nil {
			_, err = w.Write(f.content)
		}
		if err != nil {
			return nil, fmt.Errorf("licensing: write %s: %w", f.name, err)
		}
	}
	if err := archive.Close(); err != nil {
		return nil, fmt.Errorf("licensing: close archive: %w", err)
	}
	return buf.Bytes(), nil
}

// BuildPackage is the zip the customer installs, with the stored bytes.
func (l License) BuildPackage() ([]byte, error) {
	return buildArchive(archiveFile{name: LicenseFileName, content: l.Token}, archiveFile{name: TenantsFileName, content: l.TenantsFile})
}
