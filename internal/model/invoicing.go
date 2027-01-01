package model

// InvoiceDraft is everything a person must confirm before an invoice is applied
// for. It is comparable so that a submission can be rejected when anything
// changed after the confirmation.
type InvoiceDraft struct {
	AmountCents int64
	Title       string
	TaxNo       string
	Email       string
	Project     string
}

// InvoicePreview is either a draft that can be submitted or the reason why the
// account cannot be invoiced automatically.
type InvoicePreview struct {
	ID      string
	Account string
	Draft   *InvoiceDraft
	Blocked string
	Error   string
}

type InvoiceOutcome string

const (
	InvoiceSubmitted InvoiceOutcome = "submitted"
	// InvoiceNotSubmitted guarantees that no application was created.
	InvoiceNotSubmitted InvoiceOutcome = "not_submitted"
	// InvoiceUnknown means the request was sent but its result was not received,
	// so the application may exist. It must never be retried automatically.
	InvoiceUnknown InvoiceOutcome = "unknown"
)

type InvoiceResult struct {
	ID            string
	Account       string
	Outcome       InvoiceOutcome
	ApplicationNo string
	Message       string
}

// InvoiceBlockedError explains why an account cannot be invoiced automatically.
// Its text is safe to show on the page.
type InvoiceBlockedError struct{ Reason string }

func (err *InvoiceBlockedError) Error() string { return err.Reason }

// InvoiceUnknownError wraps a failure that happened after an application may
// already have reached the provider.
type InvoiceUnknownError struct{ Err error }

func (err *InvoiceUnknownError) Error() string { return err.Err.Error() }
func (err *InvoiceUnknownError) Unwrap() error { return err.Err }
