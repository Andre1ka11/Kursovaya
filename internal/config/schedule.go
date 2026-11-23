package config

import (
	"errors"
	"net/url"
)

func (s Schedule) Validate() error {
	if s.CalendarURL == "" {
		return nil
	}
	u, err := url.Parse(s.CalendarURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("AGENT_CALENDAR_ICAL_URL must be an HTTPS calendar URL")
	}
	return nil
}
