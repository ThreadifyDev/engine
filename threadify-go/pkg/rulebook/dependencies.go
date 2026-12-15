package rulebook

// RequiredStep captures the report seen by the rule, even if the same step
// runs again later. An empty key means there was no identifiable occurrence.
type RequiredStep struct {
	Group          *DependencyExpression `json:"group,omitempty"`
	Condition      string                `json:"condition"`
	StepName       string                `json:"stepName"`
	IdempotencyKey string                `json:"idempotencyKey"`
	Status         string                `json:"status"`
}

func (dep RequiredStep) Satisfied() bool {
	return dep.Status == "success" || (dep.Condition == "has" && dep.Status != "missing")
}

type dependencyKey struct {
	name, condition string
}

// AddRequirements keeps the first occurrence of each evaluated predicate,
// in evaluation order. A grant is merged before the subsequent step report.
func (result *Result) AddRequirements(deps []RequiredStep) {
	if len(deps) == 0 {
		return
	}
	if result.requiredIndex == nil {
		result.requiredIndex = make(map[dependencyKey]struct{}, len(deps))
	}
	// A group describes consecutive observations from one rule. If another
	// rule already recorded a member, retain the rows but drop the partial
	// group so it cannot consume a different rule's observations.
	groupStart, groupEnd := 0, 0
	for i, dep := range deps {
		if dep.Group != nil {
			groupStart = len(result.RequiredSteps)
			groupEnd = i + dep.Group.observedLeaves()
		}
		key := dependencyKey{dep.StepName, dep.Condition}
		if _, seen := result.requiredIndex[key]; seen {
			if i < groupEnd && groupStart < len(result.RequiredSteps) {
				result.RequiredSteps[groupStart].Group = nil
			}
			continue
		}
		result.requiredIndex[key] = struct{}{}
		result.RequiredSteps = append(result.RequiredSteps, dep)
	}
}

func (expr *DependencyExpression) observedLeaves() int {
	if expr.Result == nil {
		return 0
	}
	if len(expr.Children) == 0 {
		return 1
	}
	count := 0
	for _, child := range expr.Children {
		count += child.observedLeaves()
	}
	return count
}

// DependencyExpression is an immutable logical tree. Op is and/or for groups
// or has/succeeded for leaves. Result stays nil on short-circuited branches.
type DependencyExpression struct {
	Op       string                  `json:"op"`
	StepName string                  `json:"stepName,omitempty"`
	Children []*DependencyExpression `json:"children,omitempty"`
	Result   *bool                   `json:"result,omitempty"`
}

// Match only observations from this exact rule, in JavaScript evaluation
// order. A different trace (e.g. eagerly evaluated aliases) stays flat.
func (expr *DependencyExpression) match(steps []RequiredStep) *DependencyExpression {
	index := 0
	var visit func(*DependencyExpression) *DependencyExpression
	visit = func(node *DependencyExpression) *DependencyExpression {
		snapshot := *node
		var value bool
		if len(node.Children) == 0 {
			if index >= len(steps) {
				return nil
			}
			step := steps[index]
			if step.StepName != node.StepName || step.Condition != node.Op {
				return nil
			}
			index++
			value = step.Satisfied()
		} else {
			snapshot.Children = append([]*DependencyExpression(nil), node.Children...)
			for i, child := range node.Children {
				observed := visit(child)
				if observed == nil {
					return nil
				}
				snapshot.Children[i] = observed
				value = *observed.Result
				if node.shortCircuits(value) {
					break
				}
			}
		}
		snapshot.Result = &value
		return &snapshot
	}
	group := visit(expr)
	if index != len(steps) {
		return nil
	}
	return group
}

func (expr *DependencyExpression) shortCircuits(value bool) bool {
	return (expr.Op == "or" && value) || (expr.Op == "and" && !value)
}
