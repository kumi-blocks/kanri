package domain

import "github.com/kumi-blocks/libs/kumi-core/go/errs"

var (
	ErrContractMismatch    = errs.Define("KANRI-0009", "license_contract_mismatch", 422, 9, "License does not match the contract")
	ErrLicenseNotFound     = errs.Define("KANRI-0010", "license_not_found", 404, 5, "License not found")
	ErrLicenseNotAvailable = errs.Define("KANRI-0011", "license_not_available", 409, 9, "License cancelled or superseded")
	ErrTokenRejected       = errs.Define("KANRI-0013", "license_token_rejected", 422, 3, "License token rejected")
)
