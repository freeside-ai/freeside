package signet

func HTTPRoutePatterns() []string {
	routes := httpHandler{}.routes()
	patterns := make([]string, 0, len(routes))
	for _, route := range routes {
		patterns = append(patterns, route.pattern)
	}
	return patterns
}

func EmbeddedOpenAPISpec() []byte {
	return embeddedOpenAPISpec
}
