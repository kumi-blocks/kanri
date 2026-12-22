package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
)

// DownloadPackageInput has the tenant apart from the actor: an operator names it, and a customer has only its own.
type DownloadPackageInput struct {
	Actor     audit.Actor
	TenantID  ids.UUID
	LicenseID ids.UUID
}

type DownloadPackage struct {
	deps Deps
}

func NewDownloadPackage(deps Deps) *DownloadPackage {
	return &DownloadPackage{deps: deps}
}

// Execute answers the zip with the stored bytes. It is a command because the download is in the trails.
func (uc *DownloadPackage) Execute(ctx context.Context, in DownloadPackageInput) ([]byte, error) {
	var out []byte
	err := uc.deps.UnitOfWork.RunInTx(ctx, func(ctx context.Context) error {
		l, err := uc.deps.Licenses.LockLicense(ctx, in.TenantID, in.LicenseID)
		if err != nil {
			return err
		}
		if err = l.CheckAvailable(); err != nil {
			return err
		}
		if out, err = l.BuildPackage(); err != nil {
			return err
		}
		return uc.deps.recordAct(ctx, l, in.Actor, "license.downloaded", "")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
