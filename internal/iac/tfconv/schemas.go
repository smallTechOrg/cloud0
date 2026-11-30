package tfconv

// REST field → Terraform argument tables (Google provider v6 docs:
// monitoring_alert_policy, monitoring_uptime_check_config, billing_budget).
// Keys are the REST (camelCase) names; a field missing here is an error.

var aggregationSchema = schema{
	"alignmentPeriod":    attr(),
	"perSeriesAligner":   attr(),
	"crossSeriesReducer": attr(),
	"groupByFields":      attr(),
}

var triggerSchema = schema{"count": attr(), "percent": attr()}

var sqlDateTimeSchema = schema{"hours": attr(), "minutes": attr(), "seconds": attr(), "nanos": attr()}

var conditionSchema = schema{
	"name":        drop(),
	"displayName": attr(),
	"conditionThreshold": block(schema{
		"filter":                  filter(),
		"comparison":              attr(),
		"thresholdValue":          attr(),
		"duration":                attr(),
		"trigger":                 block(triggerSchema),
		"aggregations":            blocks(aggregationSchema),
		"denominatorFilter":       filter(),
		"denominatorAggregations": blocks(aggregationSchema),
		"evaluationMissingData":   attr(),
		"forecastOptions":         block(schema{"forecastHorizon": attr()}),
	}),
	"conditionAbsent": block(schema{
		"filter":       filter(),
		"duration":     attr(),
		"trigger":      block(triggerSchema),
		"aggregations": blocks(aggregationSchema),
	}),
	"conditionMatchedLog": block(schema{
		"filter":          filter(),
		"labelExtractors": mapAttr(),
	}),
	"conditionMonitoringQueryLanguage": block(schema{
		"query":                 attr(),
		"duration":              attr(),
		"trigger":               block(triggerSchema),
		"evaluationMissingData": attr(),
	}),
	"conditionPrometheusQueryLanguage": block(schema{
		"query":                   attr(),
		"duration":                attr(),
		"evaluationInterval":      attr(),
		"labels":                  mapAttr(),
		"ruleGroup":               attr(),
		"alertRule":               attr(),
		"disableMetricValidation": attr(),
	}),
	"conditionSql": block(schema{
		"query":   attr(),
		"minutes": block(schema{"periodicity": attr()}),
		"hourly":  block(schema{"periodicity": attr(), "minuteOffset": attr()}),
		"daily": block(schema{
			"periodicity":   attr(),
			"executionTime": block(sqlDateTimeSchema),
		}),
		"rowCountTest": block(schema{"comparison": attr(), "threshold": attr()}),
		"booleanTest":  block(schema{"column": attr()}),
	}),
}

var policySchema = schema{
	"name":                 drop(),
	"creationRecord":       drop(),
	"mutationRecord":       drop(),
	"validity":             drop(),
	"displayName":          attr(),
	"combiner":             attr(),
	"enabled":              attr(),
	"severity":             attr(),
	"notificationChannels": attr(),
	"userLabels":           mapAttr(),
	"conditions":           blocks(conditionSchema),
	"alertStrategy": block(schema{
		"autoClose":             attr(),
		"notificationPrompts":   attr(),
		"notificationRateLimit": block(schema{"period": attr()}),
		"notificationChannelStrategy": blocks(schema{
			"notificationChannelNames": attr(),
			"renotifyInterval":         attr(),
		}),
	}),
	"documentation": block(schema{
		"content":  attr(),
		"mimeType": attr(),
		"subject":  attr(),
		"links":    blocks(schema{"displayName": attr(), "url": attr()}),
	}),
}

var pingSchema = schema{"pingsCount": attr()}

var uptimeSchema = schema{
	"name":             drop(),
	"uptimeCheckId":    drop(),
	"isInternal":       drop(),
	"internalCheckers": drop(),
	"displayName":      attr(),
	"period":           attr(),
	"timeout":          attr(),
	"checkerType":      attr(),
	"logCheckFailures": attr(),
	"selectedRegions":  attr(),
	"userLabels":       mapAttr(),
	"contentMatchers": blocks(schema{
		"content": attr(),
		"matcher": attr(),
		"jsonPathMatcher": block(schema{
			"jsonPath":    attr(),
			"jsonMatcher": attr(),
		}),
	}),
	"httpCheck": block(schema{
		"requestMethod":              attr(),
		"useSsl":                     attr(),
		"validateSsl":                attr(),
		"path":                       attr(),
		"port":                       attr(),
		"maskHeaders":                attr(),
		"headers":                    mapAttr(),
		"contentType":                attr(),
		"customContentType":          attr(),
		"body":                       attr(),
		"authInfo":                   block(schema{"username": attr(), "password": attr()}),
		"serviceAgentAuthentication": block(schema{"type": attr()}),
		"acceptedResponseStatusCodes": blocks(schema{
			"statusValue": attr(),
			"statusClass": attr(),
		}),
		"pingConfig": block(pingSchema),
	}),
	"tcpCheck": block(schema{"port": attr(), "pingConfig": block(pingSchema)}),
	"monitoredResource": block(schema{
		"type":   attr(),
		"labels": mapAttr(),
	}),
	"resourceGroup": block(schema{"resourceType": attr(), "groupId": attr()}),
	"syntheticMonitor": block(schema{
		"cloudFunctionV2": renamed("cloud_function_v2", block(schema{"name": attr()})),
	}),
}

var dateSchema = schema{"year": attr(), "month": attr(), "day": attr()}

var budgetSchema = schema{
	"name":           drop(),
	"etag":           drop(),
	"displayName":    attr(),
	"ownershipScope": attr(),
	"amount": block(schema{
		"specifiedAmount": block(schema{
			"currencyCode": attr(),
			"units":        attr(),
			"nanos":        attr(),
		}),
		"lastPeriodAmount": {kind: kTrue},
	}),
	"budgetFilter": block(schema{
		"projects":             attr(),
		"resourceAncestors":    attr(),
		"services":             attr(),
		"creditTypes":          attr(),
		"subaccounts":          attr(),
		"creditTypesTreatment": attr(),
		"calendarPeriod":       attr(),
		"labels":               {kind: kLabelList},
		"customPeriod": block(schema{
			"startDate": block(dateSchema),
			"endDate":   block(dateSchema),
		}),
	}),
	"thresholdRules": blocks(schema{
		"thresholdPercent": attr(),
		"spendBasis":       attr(),
	}),
	"notificationsRule": renamed("all_updates_rule", block(schema{
		"pubsubTopic":                    attr(),
		"schemaVersion":                  attr(),
		"monitoringNotificationChannels": attr(),
		"disableDefaultIamRecipients":    attr(),
		"enableProjectLevelRecipients":   attr(),
	})),
}
