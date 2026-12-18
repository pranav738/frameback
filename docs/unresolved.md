# Unresolved learning questions

## 1. Reader embedding and the upload error wrapper

- [ ] Revisit until the implementation is understandable.

**Question:** Why wrap an existing io.Reader in `struct{ io.Reader }` and define
another Read method when the SDK could call the original reader directly?

Topics to work through later:

- Embedded interface fields versus named fields and promoted methods.
- How uploadReader still satisfies io.Reader and delegates to the original reader.
- How the SDK treats bare io.ErrUnexpectedEOF during unknown-length uploads.
- Why wrapping that error changes SDK behavior while preserving errors.Is.
- The test that reproduced an incorrectly successful truncated upload.

Code: [uploadReader and Put](../internal/storage/s3.go).
Test: TestPutReaderFailureIntegration in [s3_test.go](../internal/storage/s3_test.go).

Implementation commit: `0b2010377fb9936fd51395125d90a1d10406e9b4` — streaming S3 Put adapter and its tests.
