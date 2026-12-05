package todoist

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Task struct {
	ID         string `json:"id"`
	Content    string `json:"content"`
	ProjectID  string `json:"project_id"`
	SectionID  string `json:"section_id"`
	ParentID   string `json:"parent_id"`
	Priority   int    `json:"priority"` // 1(normal)..4(urgent) in Todoist API
	Due        *Due   `json:"due"`
	Order      int    `json:"order"`
	ChildOrder int    `json:"child_order"`
	// Resolved display fields (not from API)
	ProjectName  string `json:"-"`
	SectionName  string `json:"-"`
	ProjectOrder int    `json:"-"`
	SectionOrder int    `json:"-"`
}

type Due struct {
	Date        string `json:"date"`
	String      string `json:"string"`
	Datetime    string `json:"datetime"`
	IsRecurring bool   `json:"is_recurring"`
}

func (t Task) DueLabel() string {
	if t.Due == nil {
		return ""
	}
	if t.Due.String != "" {
		return t.Due.String
	}
	return t.Due.Date
}

type Project struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ChildOrder int    `json:"child_order"`
	Order      int    `json:"order"`
}

type Section struct {
	ID           string `json:"id"`
	ProjectID    string `json:"project_id"`
	Name         string `json:"name"`
	Order        int    `json:"order"`
	SectionOrder int    `json:"section_order"`
}

type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

func New(token string) *Client {
	return &Client{
		BaseURL:    "https://api.todoist.com/api/v1",
		Token:      token,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values) ([]byte, int, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	u := base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return b, resp.StatusCode, nil
}

func decodePage[T any](b []byte) ([]T, string, error) {
	// API v1 returns paginated envelope {"results":[...], "next_cursor": "..."}.
	// v2 returned arrays.
	var out []T
	if err := json.Unmarshal(b, &out); err == nil {
		return out, "", nil
	}
	var env struct {
		Results    []T     `json:"results"`
		NextCursor *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, "", fmt.Errorf("decode page: %w", err)
	}
	cursor := ""
	if env.NextCursor != nil {
		cursor = *env.NextCursor
	}
	return env.Results, cursor, nil
}

func getAllPagesTyped[T any](c *Client, ctx context.Context, path string, q url.Values) ([]T, error) {
	var all []T
	cursor := ""
	for {
		qq := url.Values{}
		for k, vs := range q {
			for _, v := range vs {
				qq.Add(k, v)
			}
		}
		qq.Set("limit", "200")
		if cursor != "" {
			qq.Set("cursor", cursor)
		}
		b, status, err := c.do(ctx, http.MethodGet, path, qq)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			return nil, fmt.Errorf("todoist %s: status %d: %s", path, status, strings.TrimSpace(string(b)))
		}
		items, next, err := decodePage[T](b)
		if err != nil {
			return nil, fmt.Errorf("todoist %s: %w", path, err)
		}
		all = append(all, items...)
		if next == "" || len(items) == 0 {
			break
		}
		cursor = next
	}
	return all, nil
}

func (c *Client) ListTasks(ctx context.Context, filter, projectID string) ([]Task, error) {
	q := url.Values{}
	path := "/tasks"
	if strings.TrimSpace(filter) != "" {
		// v1 uses /tasks/filter?query=...
		path = "/tasks/filter"
		q.Set("query", filter)
	}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	tasks, err := getAllPagesTyped[Task](c, ctx, path, q)
	if err != nil {
		return nil, fmt.Errorf("todoist list tasks: %w", err)
	}
	return tasks, nil
}

func (c *Client) ListProjects(ctx context.Context) ([]Project, error) {
	out, err := getAllPagesTyped[Project](c, ctx, "/projects", nil)
	if err != nil {
		return nil, fmt.Errorf("todoist list projects: %w", err)
	}
	return out, nil
}

func (c *Client) ListSections(ctx context.Context, projectID string) ([]Section, error) {
	q := url.Values{}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	out, err := getAllPagesTyped[Section](c, ctx, "/sections", q)
	if err != nil {
		return nil, fmt.Errorf("todoist list sections: %w", err)
	}
	return out, nil
}

func (c *Client) CloseTask(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("todoist close task: empty id")
	}
	b, status, err := c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(id)+"/close", nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("todoist close task: status %d: %s", status, strings.TrimSpace(string(b)))
	}
	return nil
}

func projectOrder(p Project) int {
	if p.ChildOrder != 0 {
		return p.ChildOrder
	}
	return p.Order
}

func sectionOrder(s Section) int {
	if s.SectionOrder != 0 {
		return s.SectionOrder
	}
	return s.Order
}

func taskOrder(t Task) int {
	if t.ChildOrder != 0 {
		return t.ChildOrder
	}
	return t.Order
}

// ListActiveTasks fetches tasks and resolves project/section names.
// It is best-effort for name resolution: task listing still succeeds if
// projects/sections cannot be fetched.
func (c *Client) ListActiveTasks(ctx context.Context, filter, projectID string) ([]Task, error) {
	tasks, err := c.ListTasks(ctx, filter, projectID)
	if err != nil {
		return nil, err
	}
	projects, _ := c.ListProjects(ctx)
	projectNames := map[string]string{}
	projectOrders := map[string]int{}
	for _, p := range projects {
		projectNames[p.ID] = p.Name
		projectOrders[p.ID] = projectOrder(p)
	}

	// Fetch all sections. If that fails, fall back to per-project.
	sections, err := c.ListSections(ctx, "")
	if err != nil {
		seen := map[string]bool{}
		for _, t := range tasks {
			if t.ProjectID == "" || seen[t.ProjectID] {
				continue
			}
			seen[t.ProjectID] = true
			secs, _ := c.ListSections(ctx, t.ProjectID)
			sections = append(sections, secs...)
		}
	}
	sectionNames := map[string]string{}
	sectionOrders := map[string]int{}
	sectionProject := map[string]string{}
	for _, s := range sections {
		sectionNames[s.ID] = s.Name
		sectionOrders[s.ID] = sectionOrder(s)
		sectionProject[s.ID] = s.ProjectID
	}

	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}

	for i := range tasks {
		tasks[i].ProjectName = projectNames[tasks[i].ProjectID]
		tasks[i].ProjectOrder = projectOrders[tasks[i].ProjectID]
		tasks[i].SectionName = sectionNames[tasks[i].SectionID]
		tasks[i].SectionOrder = sectionOrders[tasks[i].SectionID]
		// Orphan rule: parent not in fetched set => treat as top-level.
		if tasks[i].ParentID != "" {
			if _, ok := byID[tasks[i].ParentID]; !ok {
				tasks[i].ParentID = ""
			}
		}
		// If section belongs to another project (shouldn't happen), keep name but don't break sort.
		_ = sectionProject
	}

	// Structural sort: project order, then no-section first, then section order,
	// then tree order (parent before children), then child_order.
	rootOf := func(t Task) string {
		seen := map[string]bool{}
		cur := t
		for cur.ParentID != "" {
			if seen[cur.ID] {
				break
			}
			seen[cur.ID] = true
			p, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			cur = p
		}
		return cur.ID
	}

	rootKey := map[string]Task{}
	for _, t := range tasks {
		rid := rootOf(t)
		if _, ok := rootKey[rid]; !ok {
			rootKey[rid] = byID[rid]
		}
	}

	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		if a.ProjectOrder != b.ProjectOrder {
			return a.ProjectOrder < b.ProjectOrder
		}
		if a.ProjectName != b.ProjectName {
			return a.ProjectName < b.ProjectName
		}
		// No-section tasks come first within their project.
		aNoSec := a.SectionID == ""
		bNoSec := b.SectionID == ""
		if aNoSec != bNoSec {
			return aNoSec
		}
		if a.SectionOrder != b.SectionOrder {
			return a.SectionOrder < b.SectionOrder
		}
		if a.SectionName != b.SectionName {
			return a.SectionName < b.SectionName
		}

		ra := rootKey[rootOf(a)]
		rb := rootKey[rootOf(b)]
		if ra.ID != rb.ID {
			if taskOrder(ra) != taskOrder(rb) {
				return taskOrder(ra) < taskOrder(rb)
			}
			return ra.Content < rb.Content
		}

		// same root tree: depth-first by child_order
		// build ancestry paths
		path := func(t Task) []string {
			var p []string
			cur := t
			seen := map[string]bool{}
			for {
				p = append([]string{cur.ID}, p...)
				if cur.ParentID == "" || seen[cur.ID] {
					break
				}
				seen[cur.ID] = true
				nxt, ok := byID[cur.ParentID]
				if !ok {
					break
				}
				cur = nxt
			}
			return p
		}
		pa, pb := path(a), path(b)
		for k := 0; k < len(pa) && k < len(pb); k++ {
			if pa[k] == pb[k] {
				continue
			}
			ta, tb := byID[pa[k]], byID[pb[k]]
			if taskOrder(ta) != taskOrder(tb) {
				return taskOrder(ta) < taskOrder(tb)
			}
			return ta.Content < tb.Content
		}
		if len(pa) != len(pb) {
			return len(pa) < len(pb)
		}
		return a.Content < b.Content
	})

	return tasks, nil
}

type NavTarget struct {
	GroupID      string
	TopLevelID   string
	Target       Task
	Breadcrumb   string
	ProgressHint string
}

func taskLabel(t Task) string { return t.Content }

func sortTasksInPlace(tasks []Task) {
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		if taskOrder(a) != taskOrder(b) {
			return taskOrder(a) < taskOrder(b)
		}
		return a.Content < b.Content
	})
}

// BuildNavTargets returns one navigation target per group.
// Group rule (per section):
// - flat section (all top-level tasks have no children): one group for whole section, target = first task by child_order.
// - tree section (any top-level task has children): one group per top-level task, target = first incomplete leaf DFS by child_order.
// - no-section tasks: one group per top-level task.
// Mixed section => tree section.
func BuildNavTargets(tasks []Task) []NavTarget {
	byID := map[string]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	children := map[string][]Task{}
	var roots []Task
	for _, t := range tasks {
		if t.ParentID != "" {
			if _, ok := byID[t.ParentID]; ok {
				children[t.ParentID] = append(children[t.ParentID], t)
				continue
			}
		}
		roots = append(roots, t)
	}
	for pid := range children {
		sortTasksInPlace(children[pid])
	}

	var firstLeaf func(Task) Task
	firstLeaf = func(t Task) Task {
		ch := children[t.ID]
		if len(ch) == 0 {
			return t
		}
		return firstLeaf(ch[0])
	}

	breadcrumb := func(leaf Task) string {
		cur := leaf
		var chain []Task
		seen := map[string]bool{}
		for {
			chain = append([]Task{cur}, chain...)
			if cur.ParentID == "" || seen[cur.ID] {
				break
			}
			seen[cur.ID] = true
			p, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			cur = p
		}
		out := []string{}
		add := func(v string) {
			v = strings.TrimSpace(v)
			if v == "" {
				return
			}
			if len(out) > 0 && out[len(out)-1] == v {
				return
			}
			out = append(out, v)
		}
		if leaf.ProjectName != "" {
			add(leaf.ProjectName)
		}
		if leaf.SectionName != "" {
			add(leaf.SectionName)
		}
		for _, t := range chain {
			add(t.Content)
		}
		return strings.Join(out, " / ")
	}

	// Group roots by project+section key.
	type secKey struct {
		projectID string
		sectionID string
	}
	type secGroup struct {
		key          secKey
		projectName  string
		projectOrder int
		sectionName  string
		sectionOrder int
		noSection    bool
		roots        []Task
	}
	groupIndex := map[secKey]int{}
	var groups []secGroup
	for _, r := range roots {
		k := secKey{projectID: r.ProjectID, sectionID: r.SectionID}
		idx, ok := groupIndex[k]
		if !ok {
			idx = len(groups)
			groupIndex[k] = idx
			groups = append(groups, secGroup{
				key:          k,
				projectName:  r.ProjectName,
				projectOrder: r.ProjectOrder,
				sectionName:  r.SectionName,
				sectionOrder: r.SectionOrder,
				noSection:    r.SectionID == "",
			})
		}
		groups[idx].roots = append(groups[idx].roots, r)
	}
	// sort groups by project/section order
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.projectOrder != b.projectOrder {
			return a.projectOrder < b.projectOrder
		}
		if a.projectName != b.projectName {
			return a.projectName < b.projectName
		}
		if a.noSection != b.noSection {
			return a.noSection
		}
		if a.sectionOrder != b.sectionOrder {
			return a.sectionOrder < b.sectionOrder
		}
		return a.sectionName < b.sectionName
	})
	for i := range groups {
		sortTasksInPlace(groups[i].roots)
	}

	var targets []NavTarget
	for _, g := range groups {
		isFlat := false
		if g.noSection {
			isFlat = false
		} else {
			isFlat = true
			for _, r := range g.roots {
				if len(children[r.ID]) > 0 {
					isFlat = false
					break
				}
			}
		}

		if isFlat {
			if len(g.roots) == 0 {
				continue
			}
			target := g.roots[0]
			hint := fmt.Sprintf("1 of %d open", len(g.roots))
			targets = append(targets, NavTarget{
				GroupID:      g.key.projectID + "|" + g.key.sectionID + "|__flat__",
				TopLevelID:   target.ID,
				Target:       target,
				Breadcrumb:   breadcrumb(target),
				ProgressHint: hint,
			})
			continue
		}

		for _, root := range g.roots {
			leaf := firstLeaf(root)
			targets = append(targets, NavTarget{
				GroupID:    root.ID,
				TopLevelID: root.ID,
				Target:     leaf,
				Breadcrumb: breadcrumb(leaf),
			})
		}
	}
	return targets
}
