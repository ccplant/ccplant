package libsqlpool

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
)

// OpenReadOnly prevents the local driver from creating or changing a file.
// Remote migration callers issue read statements using their supplied token.
func OpenReadOnly(databaseURL, authToken string) (*sql.DB, error) {
	if IsRemote(databaseURL) {
		return Open(databaseURL, authToken)
	}
	filename := databaseURL
	if !strings.HasPrefix(filename, "file:") {
		absolute, err := filepath.Abs(filename)
		if err != nil {
			return nil, err
		}
		filename = (&url.URL{Scheme: "file", Path: absolute}).String()
	}
	uri, err := url.Parse(filename)
	if err != nil {
		return nil, err
	}
	query := uri.Query()
	query.Set("mode", "ro")
	uri.RawQuery = query.Encode()
	return Open(uri.String(), authToken)
}
