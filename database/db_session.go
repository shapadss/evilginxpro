package database

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/tidwall/buntdb"
)

const SessionTable = "sessions"

type Session struct {
	Id           int                                `json:"id"`
	Phishlet     string                             `json:"phishlet"`
	LandingURL   string                             `json:"landing_url"`
	Username     string                             `json:"username"`
	Password     string                             `json:"password"`
	Custom       map[string]string                  `json:"custom"`
	BodyTokens   map[string]string                  `json:"body_tokens"`
	HttpTokens   map[string]string                  `json:"http_tokens"`
	CookieTokens map[string]map[string]*CookieToken `json:"tokens"`
	SessionId    string                             `json:"session_id"`
	UserAgent    string                             `json:"useragent"`
	RemoteAddr   string                             `json:"remote_addr"`
	CreateTime   int64                              `json:"create_time"`
	UpdateTime   int64                              `json:"update_time"`
	Cmsgid       string                             `json:"cmsgid"`
	Tmsgid       string                             `json:"tmsgid"`
	Reviewed     bool                               `json:"reviewed"`

	// GeoIP data captured at session creation. These are first-class columns
	// (not stuffed into Custom) so the dashboard and the API can filter,
	// sort and export on them without digging through a JSON blob.
	GeoCountryCode  string  `json:"geo_country_code"`
	GeoCountry      string  `json:"geo_country"`
	GeoCity         string  `json:"geo_city"`
	GeoISP          string  `json:"geo_isp"`
	GeoASN          string  `json:"geo_asn"`
	GeoLat          float64 `json:"geo_lat"`
	GeoLon          float64 `json:"geo_lon"`
	GeoIsVPN        bool    `json:"geo_vpn"`
	GeoIsProxy      bool    `json:"geo_proxy"`
	GeoIsDatacenter bool    `json:"geo_datacenter"`
}

// SessionGeo is a small carrier for the GeoIP values collected before the
// session row exists. The proxy fills one of these in memory, creates the
// session, then writes it with sessionsUpdateGeo in a single update.
type SessionGeo struct {
	CountryCode  string  `json:"geo_country_code"`
	Country      string  `json:"geo_country"`
	City         string  `json:"geo_city"`
	ISP          string  `json:"geo_isp"`
	ASN          string  `json:"geo_asn"`
	Lat          float64 `json:"geo_lat"`
	Lon          float64 `json:"geo_lon"`
	IsVPN        bool    `json:"geo_vpn"`
	IsProxy      bool    `json:"geo_proxy"`
	IsDatacenter bool    `json:"geo_datacenter"`
}

// customFields renders the geo block as the flat Custom keys older clients
// and the web panel still read. Keeping them in sync here means one single
// database write covers both the typed columns and the legacy blob - the
// in-memory Session alone was never enough, because sessionsCreate stores its
// own struct and silently discarded whatever Custom map the caller had built.
func (g SessionGeo) customFields() map[string]string {
	m := map[string]string{
		"geo_country_code": g.CountryCode,
		"geo_country_name": g.Country,
		"geo_city_name":    g.City,
		"geo_latitude":     strconv.FormatFloat(g.Lat, 'f', 4, 64),
		"geo_longitude":    strconv.FormatFloat(g.Lon, 'f', 4, 64),
		"geo_isp":          g.ISP,
		"geo_asn":          g.ASN,
	}
	if g.IsVPN {
		m["geo_vpn"] = "true"
	}
	if g.IsProxy {
		m["geo_proxy"] = "true"
	}
	if g.IsDatacenter {
		m["geo_datacenter"] = "true"
	}
	if jf, err := json.Marshal(g); err == nil {
		m["geoip"] = string(jf)
	}
	return m
}

type CookieToken struct {
	Name     string
	Value    string
	Path     string
	HttpOnly bool
	Secure   bool
}

func (d *Database) sessionsInit() {
	d.db.CreateIndex("sessions_id", SessionTable+":*", buntdb.IndexJSON("id"))
	d.db.CreateIndex("sessions_sid", SessionTable+":*", buntdb.IndexJSON("session_id"))
}

func (d *Database) sessionsCreate(sid string, phishlet string, landing_url string, useragent string, remote_addr string) (*Session, error) {
	_, err := d.sessionsGetBySid(sid)
	if err == nil {
		return nil, fmt.Errorf("session already exists: %s", sid)
	}

	id, _ := d.getNextId(SessionTable)

	s := &Session{
		Id:           id,
		Phishlet:     phishlet,
		LandingURL:   landing_url,
		Username:     "",
		Password:     "",
		Custom:       make(map[string]string),
		BodyTokens:   make(map[string]string),
		HttpTokens:   make(map[string]string),
		CookieTokens: make(map[string]map[string]*CookieToken),
		SessionId:    sid,
		UserAgent:    useragent,
		RemoteAddr:   remote_addr,
		CreateTime:   time.Now().UTC().Unix(),
		UpdateTime:   time.Now().UTC().Unix(),
		Cmsgid:       "",
		Tmsgid:       "",
	}

	jf, _ := json.Marshal(s)

	err = d.db.Update(func(tx *buntdb.Tx) error {
		tx.Set(d.genIndex(SessionTable, id), string(jf), nil)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (d *Database) sessionsList() ([]*Session, error) {
	sessions := []*Session{}
	err := d.db.View(func(tx *buntdb.Tx) error {
		tx.Ascend("sessions_id", func(key, val string) bool {
			s := &Session{}
			if err := json.Unmarshal([]byte(val), s); err == nil {
				sessions = append(sessions, s)
			}
			return true
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sessions, nil
}

func (d *Database) sessionsUpdateCmsgid(sid string, cmsgid string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.Cmsgid = cmsgid
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdateTmsgid(sid string, tmsgid string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.Tmsgid = tmsgid
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdateUsername(sid string, username string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.Username = username
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdatePassword(sid string, password string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.Password = password
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdateCustom(sid string, name string, value string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	// A row written before the Custom map existed decodes to nil, and writing
	// into a nil map panics. Recreate it when that happens.
	if s.Custom == nil {
		s.Custom = make(map[string]string)
	}
	s.Custom[name] = value
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

// sessionsUpdateGeo writes the full geo block onto an existing session,
// including the flat Custom keys and the full JSON blob.
func (d *Database) sessionsUpdateGeo(sid string, geo SessionGeo) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	if s.Custom == nil {
		s.Custom = make(map[string]string)
	}
	for k, v := range geo.customFields() {
		s.Custom[k] = v
	}

	s.GeoCountryCode = geo.CountryCode
	s.GeoCountry = geo.Country
	s.GeoCity = geo.City
	s.GeoISP = geo.ISP
	s.GeoASN = geo.ASN
	s.GeoLat = geo.Lat
	s.GeoLon = geo.Lon
	s.GeoIsVPN = geo.IsVPN
	s.GeoIsProxy = geo.IsProxy
	s.GeoIsDatacenter = geo.IsDatacenter
	s.UpdateTime = time.Now().UTC().Unix()

	return d.sessionsUpdate(s.Id, s)
}

func (d *Database) sessionsUpdateBodyTokens(sid string, tokens map[string]string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.BodyTokens = tokens
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdateHttpTokens(sid string, tokens map[string]string) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.HttpTokens = tokens
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdateCookieTokens(sid string, tokens map[string]map[string]*CookieToken) error {
	s, err := d.sessionsGetBySid(sid)
	if err != nil {
		return err
	}
	s.CookieTokens = tokens
	s.UpdateTime = time.Now().UTC().Unix()

	err = d.sessionsUpdate(s.Id, s)
	return err
}

func (d *Database) sessionsUpdate(id int, s *Session) error {
	jf, _ := json.Marshal(s)

	err := d.db.Update(func(tx *buntdb.Tx) error {
		tx.Set(d.genIndex(SessionTable, id), string(jf), nil)
		return nil
	})
	return err
}

func (d *Database) sessionsDelete(id int) error {
	err := d.db.Update(func(tx *buntdb.Tx) error {
		_, err := tx.Delete(d.genIndex(SessionTable, id))
		return err
	})
	return err
}

func (d *Database) sessionsGetById(id int) (*Session, error) {
	s := &Session{}
	err := d.db.View(func(tx *buntdb.Tx) error {
		found := false
		err := tx.AscendEqual("sessions_id", d.getPivot(map[string]int{"id": id}), func(key, val string) bool {
			json.Unmarshal([]byte(val), s)
			found = true
			return false
		})
		if !found {
			return fmt.Errorf("session ID not found: %d", id)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (d *Database) sessionsGetBySid(sid string) (*Session, error) {
	s := &Session{}
	err := d.db.View(func(tx *buntdb.Tx) error {
		found := false
		err := tx.AscendEqual("sessions_sid", d.getPivot(map[string]string{"session_id": sid}), func(key, val string) bool {
			json.Unmarshal([]byte(val), s)
			found = true
			return false
		})
		if !found {
			return fmt.Errorf("session not found: %s", sid)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}
