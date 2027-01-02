// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

// Package s3api serves the S3 REST API, path-style, over any
// common.BucketManager. Every request is signed with Signature Version 4;
// there is no anonymous access.
package s3api

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
)

// decodeXML reads a whole XML document into v. xml.Unmarshal stops behind the
// first element, so it takes a document with a second one, or a damaged end.
func decodeXML(data []byte, v any) error {
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	root := false
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) && root {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if root {
				return errMalformedXML
			}
			root = true
			if err := d.DecodeElement(v, &t); err != nil {
				return err
			}
		case xml.CharData:
			if len(bytes.Trim(t, " \t\r\n")) > 0 {
				return errMalformedXML
			}
		case xml.Comment:
		case xml.ProcInst:
			if root && t.Target == "xml" {
				return errMalformedXML
			}
		default: // a document type
			return errMalformedXML
		}
	}
}
