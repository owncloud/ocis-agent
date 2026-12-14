package main

import (
	"encoding/xml"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// davProps is one PROPFIND response entry with the properties the restore
// probe looks at (matched by local name, any namespace).
type davProps struct {
	Href     string
	ETag     string
	Length   string
	Modified string
	FileID   string
	Size     string
	Dir      bool
	OrigName string
	OrigLoc  string
	DeleteTS string
}

type propMultistatus struct {
	Responses []struct {
		Href      string `xml:"href"`
		Propstats []struct {
			Prop struct {
				ETag     string `xml:"getetag"`
				Length   string `xml:"getcontentlength"`
				Modified string `xml:"getlastmodified"`
				FileID   string `xml:"fileid"`
				Size     string `xml:"size"`
				OrigName string `xml:"trashbin-original-filename"`
				OrigLoc  string `xml:"trashbin-original-location"`
				DeleteTS string `xml:"trashbin-delete-timestamp"`
				Type     struct {
					Collection *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

// parseProps flattens a PROPFIND multistatus: for each response the first
// non-empty value of every property across its propstats.
func parseProps(body []byte) ([]davProps, error) {
	var ms propMultistatus
	if err := xml.Unmarshal(body, &ms); err != nil {
		return nil, fmt.Errorf("parse PROPFIND response: %w", err)
	}
	first := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	var out []davProps
	for _, r := range ms.Responses {
		p := davProps{Href: r.Href}
		for _, ps := range r.Propstats {
			first(&p.ETag, ps.Prop.ETag)
			first(&p.Length, ps.Prop.Length)
			first(&p.Modified, ps.Prop.Modified)
			first(&p.FileID, ps.Prop.FileID)
			first(&p.Size, ps.Prop.Size)
			first(&p.OrigName, ps.Prop.OrigName)
			first(&p.OrigLoc, ps.Prop.OrigLoc)
			first(&p.DeleteTS, ps.Prop.DeleteTS)
			if ps.Prop.Type.Collection != nil {
				p.Dir = true
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// lastSegment returns the decoded last path segment of an href, ignoring a
// trailing slash, or "" unless it is a usable key (ocisclient.ValidKey): an
// empty or unparseable href must never become "." or "..", since a key-less
// DELETE of the trash root empties the whole trash.
func lastSegment(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	seg := path.Base(strings.TrimRight(u.Path, "/"))
	if !ocisclient.ValidKey(seg) {
		return ""
	}
	return seg
}

// nodeID returns the node id in an oCIS file id (its trash key), or "".
func nodeID(fileID string) string {
	k, _ := ocisclient.TrashKey(fileID)
	return k
}
