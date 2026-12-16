// Package reserved contains the fixed, promotion-only benchmark.
// Ship its inputs with the binary so selecting a different working directory,
// suite or case filter cannot silently change the final test.
package reserved

import "embed"

//go:embed cases/*.yaml
var Files embed.FS
