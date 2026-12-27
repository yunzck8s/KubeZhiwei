package service

// Redact before serialization so escaping, field boundaries and record separators stay intact.
func redactedLogExportEntry(e UnifiedLogEntry) *UnifiedLogEntry {
	for _, v := range []*string{&e.Status, &e.Source, &e.Service, &e.Host, &e.Target, &e.Namespace,
		&e.Pod, &e.Container, &e.Stream, &e.LogType, &e.File, &e.Message, &e.TraceID} {
		*v = SanitizeAuditText(*v)
	}
	if len(e.Fields) > 0 {
		fields := make(map[string]string, len(e.Fields))
		for key, value := range e.Fields {
			if isSuspiciousAuditKey(key) {
				value = auditRedactedPlaceholder
			}
			fields[key] = SanitizeAuditText(value)
		}
		e.Fields = fields
	}
	return &e
}
