package spec

// RefFields lists the references other services in the same environment
// can use to reach this one, e.g. ${{db.url}} or ${{files.accessKeyId}},
// so nobody has to guess field names.
func (s *Service) RefFields(name string) []string {
	r := func(fields ...string) []string {
		out := make([]string, 0, len(fields))
		for _, f := range fields {
			out = append(out, "${{"+name+"."+f+"}}")
		}
		return out
	}
	switch {
	case s == nil:
		return nil
	case s.Kind == KindBucket:
		return r("endpoint", "bucket", "accessKeyId", "secretAccessKey", "region", "host", "port", "publicEndpoint", "publicUrl")
	case s.Kind == KindDatabase && s.Database != nil:
		if !s.Database.HasDatabases() {
			return r("url", "password", "host", "port")
		}
		out := r("url", "user", "password", "name", "host", "port")
		for _, d := range s.Database.Databases {
			out = append(out, "${{"+name+"."+d.Name+".url}}", "${{"+name+"."+d.Name+".user}}", "${{"+name+"."+d.Name+".password}}")
		}
		return out
	}
	return r("host", "url")
}
