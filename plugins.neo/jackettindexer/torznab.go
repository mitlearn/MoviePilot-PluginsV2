package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const maxXMLBodyBytes = 10 << 20 // 10 MiB hard cap for Torznab XML feeds

// TorznabCategory represents one <category> or <subcat> node in Torznab capabilities XML.
type TorznabCategory struct {
	ID   int
	Name string
}

// RawJackettIndexer represents one <indexer> element from Jackett t=indexers XML.
type RawJackettIndexer struct {
	ID         string
	Title      string
	Type       string
	Language   string
	Configured string
	Categories []TorznabCategory
}

// TorznabError represents a <error code="..." description="..."/> response from Jackett.
type TorznabError struct {
	Code        string
	Description string
}

func (e *TorznabError) Error() string {
	desc := strings.TrimSpace(e.Description)
	if desc == "" {
		if e.Code != "" {
			return "Torznab error code " + e.Code
		}
		return "未知 Torznab 错误"
	}
	if idx := strings.IndexByte(desc, '\n'); idx >= 0 {
		desc = strings.TrimSpace(desc[:idx])
	}
	if strings.Contains(desc, "Exception") && strings.Contains(desc, ":") {
		parts := strings.Split(desc, ":")
		if len(parts) >= 3 {
			return strings.TrimSpace(strings.Join(parts[len(parts)-2:], ":"))
		}
		if len(parts) >= 2 {
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	return desc
}

// ParseIndexersXML streams Jackett t=indexers XML using encoding/xml and io.LimitReader (10 MiB cap).
func ParseIndexersXML(r io.Reader) ([]RawJackettIndexer, error) {
	dec := xml.NewDecoder(io.LimitReader(r, maxXMLBodyBytes))
	dec.Strict = false

	var (
		list    []RawJackettIndexer
		cur     *RawJackettIndexer
		inTitle bool
		textBuf strings.Builder
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 Jackett 索引器 XML 失败: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if local == "error" && cur == nil {
				return nil, parseErrorStartElement(t)
			}
			if local == "indexer" {
				item := RawJackettIndexer{Language: "en-US"}
				for _, attr := range t.Attr {
					switch strings.ToLower(attr.Name.Local) {
					case "id":
						item.ID = strings.TrimSpace(attr.Value)
					case "type":
						item.Type = strings.TrimSpace(attr.Value)
					case "language":
						if v := strings.TrimSpace(attr.Value); v != "" {
							item.Language = v
						}
					case "configured":
						item.Configured = strings.TrimSpace(attr.Value)
					}
				}
				cur = &item
				continue
			}
			if cur == nil {
				continue
			}
			switch local {
			case "title":
				inTitle = true
				textBuf.Reset()
			case "category", "subcat":
				if cat, ok := parseTorznabCategoryAttr(t.Attr); ok {
					cur.Categories = append(cur.Categories, cat)
				}
			}

		case xml.CharData:
			if cur != nil && inTitle {
				textBuf.Write(t)
			}

		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			if cur == nil {
				continue
			}
			if local == "title" && inTitle {
				cur.Title = strings.TrimSpace(textBuf.String())
				inTitle = false
			} else if local == "indexer" {
				if cur.ID != "" {
					if cur.Title == "" {
						cur.Title = cur.ID
					}
					list = append(list, *cur)
				}
				cur = nil
			}
		}
	}

	return list, nil
}

// ParseCapsXML streams Jackett t=caps XML and extracts Torznab category IDs and names.
func ParseCapsXML(r io.Reader) ([]TorznabCategory, error) {
	dec := xml.NewDecoder(io.LimitReader(r, maxXMLBodyBytes))
	dec.Strict = false

	var cats []TorznabCategory
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 Torznab caps XML 失败: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		local := strings.ToLower(se.Name.Local)
		if local == "error" {
			return nil, parseErrorStartElement(se)
		}
		if local == "category" || local == "subcat" {
			if cat, ok := parseTorznabCategoryAttr(se.Attr); ok {
				cats = append(cats, cat)
			}
		}
	}
	return cats, nil
}

// ParseTorznabFeedXML streams Jackett Torznab search/RSS XML and normalizes each <item>.
func ParseTorznabFeedXML(r io.Reader, siteName, indexerID string, musicEnabled bool) ([]TorrentItem, error) {
	dec := xml.NewDecoder(io.LimitReader(r, maxXMLBodyBytes))
	dec.Strict = false

	var (
		items         []TorrentItem
		inItem        bool
		itemDepth     int
		currentTag    string
		cur           TorrentItem
		enclosureLink string
		magnetLink    string
		hasLeechers   bool
		leechersVal   int
		peersVal      int
		textBuf       strings.Builder
	)

	resetItem := func() {
		cur = TorrentItem{
			SiteName:             siteName,
			IndexerID:            indexerID,
			DownloadVolumeFactor: 1.0,
			UploadVolumeFactor:   1.0,
		}
		enclosureLink = ""
		magnetLink = ""
		hasLeechers = false
		leechersVal = 0
		peersVal = 0
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 Torznab 种子 XML 失败: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if !inItem && local == "error" {
				return nil, parseErrorStartElement(t)
			}
			if !inItem && (local == "item" || local == "entry") {
				inItem = true
				itemDepth = 1
				resetItem()
				continue
			}
			if !inItem {
				continue
			}
			itemDepth++
			currentTag = local
			textBuf.Reset()

			if itemDepth == 2 {
				switch local {
				case "enclosure":
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "url":
							if enclosureLink == "" {
								enclosureLink = strings.TrimSpace(attr.Value)
							}
						case "length":
							if cur.Size == 0 {
								if sz, err := strconv.ParseInt(strings.TrimSpace(attr.Value), 10, 64); err == nil && sz > 0 {
									cur.Size = sz
								}
							}
						}
					}
				case "attr":
					var name, val string
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "name":
							name = strings.ToLower(strings.TrimSpace(attr.Value))
						case "value":
							val = strings.TrimSpace(attr.Value)
						}
					}
					switch name {
					case "seeders":
						if n, err := strconv.Atoi(val); err == nil && n >= 0 {
							cur.Seeders = n
						}
					case "peers":
						if n, err := strconv.Atoi(val); err == nil && n >= 0 {
							peersVal = n
						}
					case "leechers":
						if n, err := strconv.Atoi(val); err == nil && n >= 0 {
							hasLeechers = true
							leechersVal = n
						}
					case "size":
						if sz, err := strconv.ParseInt(val, 10, 64); err == nil && sz > 0 && cur.Size == 0 {
							cur.Size = sz
						}
					case "imdbid":
						if imdb := FormatIMDBID(val); imdb != "" {
							cur.IMDBID = imdb
						}
					case "grabs":
						if n, err := strconv.Atoi(val); err == nil && n >= 0 {
							cur.Grabs = n
						}
					case "downloadvolumefactor":
						if f, err := strconv.ParseFloat(val, 64); err == nil && f >= 0 {
							cur.DownloadVolumeFactor = f
						}
					case "uploadvolumefactor":
						if f, err := strconv.ParseFloat(val, 64); err == nil && f >= 0 {
							cur.UploadVolumeFactor = f
						}
					case "magneturl":
						if val != "" {
							magnetLink = val
						}
					case "category":
						if cur.Category == "" {
							if cid, err := strconv.Atoi(val); err == nil {
								cur.Category = mapTorznabCategoryName(cid, musicEnabled)
							}
						}
					}
				}
			}

		case xml.CharData:
			if inItem {
				textBuf.Write(t)
			}

		case xml.EndElement:
			if !inItem {
				continue
			}
			local := strings.ToLower(t.Name.Local)
			val := strings.TrimSpace(textBuf.String())

			if itemDepth == 2 && local == currentTag {
				switch local {
				case "title":
					if cur.Title == "" {
						cur.Title = val
					}
				case "description", "summary":
					if cur.Description == "" {
						cur.Description = val
					}
				case "link":
					if enclosureLink == "" && val != "" {
						enclosureLink = val
					}
				case "comments":
					if val != "" {
						cur.PageURL = val
					}
				case "guid":
					if cur.PageURL == "" && val != "" {
						cur.PageURL = val
					}
				case "pubdate", "published":
					if cur.PubDate == "" && val != "" {
						cur.PubDate = parseTorznabDate(val)
					}
				case "size":
					if cur.Size == 0 {
						if sz, err := strconv.ParseInt(val, 10, 64); err == nil && sz > 0 {
							cur.Size = sz
						}
					}
				case "category":
					if cur.Category == "" {
						if cid, err := strconv.Atoi(val); err == nil {
							cur.Category = mapTorznabCategoryName(cid, musicEnabled)
						}
					}
				}
			}

			itemDepth--
			if itemDepth <= 0 {
				inItem = false
				if magnetLink != "" {
					cur.Enclosure = magnetLink
				} else {
					cur.Enclosure = enclosureLink
				}
				if hasLeechers {
					cur.Peers = leechersVal
				} else if peersVal > cur.Seeders {
					cur.Peers = peersVal - cur.Seeders
				}
				if cur.Title != "" && cur.Enclosure != "" {
					items = append(items, cur)
				}
			}
		}
	}

	return items, nil
}

func parseErrorStartElement(se xml.StartElement) *TorznabError {
	var te TorznabError
	for _, attr := range se.Attr {
		switch strings.ToLower(attr.Name.Local) {
		case "code":
			te.Code = strings.TrimSpace(attr.Value)
		case "description":
			te.Description = strings.TrimSpace(attr.Value)
		}
	}
	return &te
}

func parseTorznabCategoryAttr(attrs []xml.Attr) (TorznabCategory, bool) {
	var id int
	var name string
	for _, attr := range attrs {
		switch strings.ToLower(attr.Name.Local) {
		case "id":
			if parsed, err := strconv.Atoi(strings.TrimSpace(attr.Value)); err == nil {
				id = parsed
			}
		case "name":
			name = strings.TrimSpace(attr.Value)
		}
	}
	if id <= 0 {
		return TorznabCategory{}, false
	}
	if name == "" {
		name = fmt.Sprintf("Category %d", id)
	}
	return TorznabCategory{ID: id, Name: name}, true
}

func mapTorznabCategoryName(catID int, musicEnabled bool) string {
	if catID <= 0 {
		return ""
	}
	switch (catID / 1000) * 1000 {
	case 2000:
		return "movie"
	case 5000:
		return "tv"
	case 3000:
		if musicEnabled {
			return "music"
		}
	}
	return ""
}

func parseTorznabDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	layouts := []string{
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		time.RFC3339Nano,
		time.RFC3339,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Local().Format("2006-01-02 15:04:05")
		}
	}
	return s
}
