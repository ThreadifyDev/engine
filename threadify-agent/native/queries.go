package main

// Query documents are fixed at build time. Model input supplies only variables.
var queries = map[string]string{
	"get_entity_profile": `query GetEntityProfile($refKey: String, $type: String, $range: String) {
  entityProfile(refKey: $refKey, type: $type) {
    id
    refKey
    name
    createdAt
    lastActiveAt
    metrics {
      totalDeliveries
      completedSuccessfully
      validationViolations
      deliveryHealthScore
      prevDeliveryHealthScore
      healthTrendSlope
      averageDeliveryTimeMs
    }
    computedMetrics(range: $range)
  }
}`,
	"get_oldest_thread": `query GetOldestThread(
  $rulebookName: String
  $rulebookVersion: Int
  $status: String
  $actor: String
  $tags: [String!]
  $startedAfter: String
  $startedBefore: String
  $completedAfter: String
  $completedBefore: String
  $limit: Int
  $offset: Int
) {
  threads(
    rulebookName: $rulebookName
    rulebookVersion: $rulebookVersion
    status: $status
    actor: $actor
    tags: $tags
    startedAfter: $startedAfter
    startedBefore: $startedBefore
    completedAfter: $completedAfter
    completedBefore: $completedBefore
    limit: $limit
    offset: $offset
  ) {
    threads {
      id
      status
      rulebookName
      rulebookVersion
      startedAt
      completedAt
      error
    }
    totalCount
  }
}`,
	"get_rulebook": `query GetRulebook($id: ID!, $version: Int) {
  rulebook(id: $id, version: $version) {
    rulebook { id name description latestVersion liveVersion isOwner createdAt updatedAt }
    version {
      version
      status
      origin
      gitCommit
      sourceFormat
      source
      contentHash
      createdAt
      createdBy
      publishedAt
      publishedBy
      imports { name version }
      rules { name description severity on before after { steps stepStatus wait waitMs } }
    }
    reach {
      followingLatest { name version status pinnedVersion }
      pinned { name version status pinnedVersion }
    }
  }
}`,
	"get_rulebook_violations": `query GetRulebookViolations(
  $rulebookName: String
  $refKey: String
  $refValue: String
  $severity: [String!]
  $startedAfter: String
  $startedBefore: String
  $limit: Int
) {
  rulebookViolations(
    rulebookName: $rulebookName
    refKey: $refKey
    refValue: $refValue
    severity: $severity
    startedAfter: $startedAfter
    startedBefore: $startedBefore
    limit: $limit
  ) {
    threadId
    stepName
    source
    notificationType
    severity
    message
    details
    timestamp
  }
}`,
	"get_thread": `query GetThread($id: ID!) {
  thread(id: $id) {
    id
    rulebookId
    rulebookName
    rulebookVersion
    status
    startedAt
    completedAt
    error
    refs
    steps {
      stepName
      idempotencyKey
      status
      retryCount
      firstSeenAt
      lastUpdatedAt
      startedAt
      finishedAt
      actor
      actorService
      latestContext
      history(limit: 20) {
        attempt
        status
        timestamp
        context
        error
        duration
        actor
        actorService
      }
    }
    notifications {
      notificationId
      source
      notificationType
      stepStatus
      validationStatus
      violationType
      severity
      message
      timestamp
    }
  }
}`,
	"list_entity_profile_types": `query { entityProfileTypes { id name type description } }`,
	"list_entity_profiles": `query ListEntityProfiles($type: String!, $search: String, $limit: Int, $offset: Int) {
  entityProfilesByType(type: $type, search: $search, limit: $limit, offset: $offset) {
    items { id refKey name }
    totalCount
  }
}`,
	"list_rulebooks": `query ListRulebooks($search: String, $limit: Int, $offset: Int) {
  rulebooks(search: $search, limit: $limit, offset: $offset) {
    totalCount
    items { id name description latestVersion liveVersion createdAt updatedAt }
  }
}`,
	"search_threads": `query SearchThreads(
  $rulebookName: String
  $rulebookVersion: Int
  $status: String
  $actor: String
  $tags: [String!]
  $startedAfter: String
  $startedBefore: String
  $completedAfter: String
  $completedBefore: String
  $limit: Int
  $offset: Int
) {
  threads(
    rulebookName: $rulebookName
    rulebookVersion: $rulebookVersion
    status: $status
    actor: $actor
    tags: $tags
    startedAfter: $startedAfter
    startedBefore: $startedBefore
    completedAfter: $completedAfter
    completedBefore: $completedBefore
    limit: $limit
    offset: $offset
  ) {
    threads {
      id
      status
      rulebookName
      rulebookVersion
      startedAt
      completedAt
      error
    }
    totalCount
  }
}`,
}
