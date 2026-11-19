package aliyun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	openapi "github.com/alibabacloud-go/darabonba-openapi/v2/client"
	ecs "github.com/alibabacloud-go/ecs-20140526/v7/client"
	"github.com/alibabacloud-go/tea/dara"
	"github.com/alibabacloud-go/tea/tea"

	"server-locker/internal/config"
	"server-locker/internal/rules"
)

type Client struct {
	cfg     config.Aliyun
	mu      sync.Mutex
	clients map[string]*ecs.Client
}

func New(cfg config.Aliyun) (*Client, error) {
	return &Client{cfg: cfg, clients: make(map[string]*ecs.Client)}, nil
}

// clientForRegion uses the regional ECS endpoint. The global
// ecs.aliyuncs.com endpoint does not support every region (for example
// cn-guangzhou returns InvalidOperation.NotSupportedEndpoint).
func (c *Client) clientForRegion(region string) (*ecs.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if client, ok := c.clients[region]; ok {
		return client, nil
	}
	cfg := &openapi.Config{
		AccessKeyId:     tea.String(c.cfg.AccessKeyID),
		AccessKeySecret: tea.String(c.cfg.AccessKeySecret),
		RegionId:        tea.String(region),
		Endpoint:        tea.String(fmt.Sprintf("ecs.%s.aliyuncs.com", region)),
	}
	client, err := ecs.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("create aliyun ecs client for %s: %w", region, err)
	}
	c.clients[region] = client
	return client, nil
}

func (c *Client) Resolve(ctx context.Context, t config.Target) (rules.Target, error) {
	if t.SecurityGroupID != "" {
		return rules.Target{RegionID: t.RegionID, GroupID: t.SecurityGroupID, GroupName: t.SecurityGroupName}, nil
	}
	client, err := c.clientForRegion(t.RegionID)
	if err != nil {
		return rules.Target{}, err
	}
	req := &ecs.DescribeSecurityGroupsRequest{
		RegionId:          tea.String(t.RegionID),
		SecurityGroupName: tea.String(t.SecurityGroupName),
		MaxResults:        tea.Int32(100),
	}
	var matches []*ecs.DescribeSecurityGroupsResponseBodySecurityGroupsSecurityGroup
	for {
		var resp *ecs.DescribeSecurityGroupsResponse
		err := retry(ctx, func() error {
			var callErr error
			resp, callErr = client.DescribeSecurityGroupsWithContext(ctx, req, &dara.RuntimeOptions{})
			return callErr
		})
		if err != nil {
			if isForbiddenRAM(err) {
				return rules.Target{}, fmt.Errorf("describe security groups: %w; the RAM user needs ecs:DescribeSecurityGroups with Resource \"*\", or configure security_group_id instead of security_group_name", err)
			}
			return rules.Target{}, fmt.Errorf("describe security groups: %w", err)
		}
		if resp.Body != nil && resp.Body.SecurityGroups != nil {
			matches = append(matches, resp.Body.SecurityGroups.SecurityGroup...)
		}
		if resp.Body == nil || tea.StringValue(resp.Body.NextToken) == "" {
			break
		}
		req.NextToken = resp.Body.NextToken
	}
	switch len(matches) {
	case 0:
		return rules.Target{}, fmt.Errorf("security group %q not found in %s", t.SecurityGroupName, t.RegionID)
	case 1:
		return rules.Target{
			RegionID:  t.RegionID,
			GroupID:   tea.StringValue(matches[0].SecurityGroupId),
			GroupName: tea.StringValue(matches[0].SecurityGroupName),
		}, nil
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, tea.StringValue(m.SecurityGroupId))
		}
		return rules.Target{}, fmt.Errorf("security group name %q is ambiguous in %s: %s; configure security_group_id instead",
			t.SecurityGroupName, t.RegionID, strings.Join(ids, ", "))
	}
}

func (c *Client) ListIngress(ctx context.Context, target rules.Target) ([]rules.Rule, error) {
	client, err := c.clientForRegion(target.RegionID)
	if err != nil {
		return nil, err
	}
	req := &ecs.DescribeSecurityGroupAttributeRequest{
		RegionId:        tea.String(target.RegionID),
		SecurityGroupId: tea.String(target.GroupID),
		Direction:       tea.String("ingress"),
		MaxResults:      tea.Int32(1000),
	}
	var out []rules.Rule
	for {
		var resp *ecs.DescribeSecurityGroupAttributeResponse
		err := retry(ctx, func() error {
			var callErr error
			resp, callErr = client.DescribeSecurityGroupAttributeWithContext(ctx, req, &dara.RuntimeOptions{})
			return callErr
		})
		if err != nil {
			return nil, fmt.Errorf("describe security group rules: %w", err)
		}
		if resp.Body != nil && resp.Body.Permissions != nil {
			for _, p := range resp.Body.Permissions.Permission {
				out = append(out, convertRule(p))
			}
		}
		if resp.Body == nil || tea.StringValue(resp.Body.NextToken) == "" {
			break
		}
		req.NextToken = resp.Body.NextToken
	}
	return out, nil
}

func convertRule(p *ecs.DescribeSecurityGroupAttributeResponseBodyPermissionsPermission) rules.Rule {
	if p == nil {
		return rules.Rule{}
	}
	port, _ := rules.ParsePortRange(tea.StringValue(p.PortRange))
	priority, _ := strconv.ParseInt(tea.StringValue(p.Priority), 10, 32)
	return rules.Rule{
		ID:          tea.StringValue(p.SecurityGroupRuleId),
		Protocol:    tea.StringValue(p.IpProtocol),
		Port:        port,
		PortRange:   tea.StringValue(p.PortRange),
		SourceCIDR:  tea.StringValue(p.SourceCidrIp),
		Description: tea.StringValue(p.Description),
		Policy:      tea.StringValue(p.Policy),
		Priority:    int32(priority),
		CreatedAt:   parseCreateTime(tea.StringValue(p.CreateTime)),
	}
}

func (c *Client) Authorize(ctx context.Context, target rules.Target, rule rules.Rule) error {
	client, err := c.clientForRegion(target.RegionID)
	if err != nil {
		return err
	}
	req := &ecs.AuthorizeSecurityGroupRequest{
		RegionId:        tea.String(target.RegionID),
		SecurityGroupId: tea.String(target.GroupID),
		ClientToken:     tea.String(newToken()),
		Permissions: []*ecs.AuthorizeSecurityGroupRequestPermissions{{
			IpProtocol:   tea.String("TCP"),
			PortRange:    tea.String(rule.PortRange),
			SourceCidrIp: tea.String(rule.SourceCIDR),
			Policy:       tea.String("accept"),
			Priority:     tea.String("1"),
			Description:  tea.String(rule.Description),
		}},
	}
	err = retry(ctx, func() error {
		_, callErr := client.AuthorizeSecurityGroupWithContext(ctx, req, &dara.RuntimeOptions{})
		return callErr
	})
	if err == nil {
		return nil
	}
	if isDuplicate(err) {
		return fmt.Errorf("%w: %v", rules.ErrRuleExists, err)
	}
	return err
}

func (c *Client) Revoke(ctx context.Context, target rules.Target, rule rules.Rule) error {
	client, err := c.clientForRegion(target.RegionID)
	if err != nil {
		return err
	}
	var req *ecs.RevokeSecurityGroupRequest
	if rule.ID != "" {
		req = &ecs.RevokeSecurityGroupRequest{
			RegionId:            tea.String(target.RegionID),
			SecurityGroupId:     tea.String(target.GroupID),
			SecurityGroupRuleId: []*string{tea.String(rule.ID)},
		}
	} else {
		req = &ecs.RevokeSecurityGroupRequest{
			RegionId:        tea.String(target.RegionID),
			SecurityGroupId: tea.String(target.GroupID),
			Permissions: []*ecs.RevokeSecurityGroupRequestPermissions{{
				IpProtocol:   tea.String(rule.Protocol),
				PortRange:    tea.String(rule.PortRange),
				SourceCidrIp: tea.String(rule.SourceCIDR),
				Policy:       tea.String(rule.Policy),
				Priority:     tea.String(strconv.Itoa(int(rule.Priority))),
				Description:  tea.String(rule.Description),
			}},
		}
	}
	err = retry(ctx, func() error {
		_, callErr := client.RevokeSecurityGroupWithContext(ctx, req, &dara.RuntimeOptions{})
		return callErr
	})
	if err == nil {
		return nil
	}
	if isNotFound(err) {
		return nil
	}
	return err
}

func retry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt*300) * time.Millisecond
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		err = fn()
		if err == nil || !retryable(err) {
			return err
		}
	}
	return err
}

func retryable(err error) bool {
	var sdkErr *tea.SDKError
	if errors.As(err, &sdkErr) {
		code := strings.ToLower(tea.StringValue(sdkErr.Code))
		if strings.Contains(code, "throttling") || strings.Contains(code, "timeout") {
			return true
		}
		if sdkErr.StatusCode != nil && *sdkErr.StatusCode >= 500 {
			return true
		}
		return false
	}
	return true
}

func isDuplicate(err error) bool {
	var sdkErr *tea.SDKError
	if errors.As(err, &sdkErr) {
		code := strings.ToLower(tea.StringValue(sdkErr.Code))
		return strings.Contains(code, "duplicate")
	}
	return false
}

func isForbiddenRAM(err error) bool {
	var sdkErr *tea.SDKError
	if errors.As(err, &sdkErr) {
		code := strings.ToLower(tea.StringValue(sdkErr.Code))
		return strings.Contains(code, "forbidden") && strings.Contains(code, "ram")
	}
	return false
}

func isNotFound(err error) bool {
	var sdkErr *tea.SDKError
	if errors.As(err, &sdkErr) {
		code := strings.ToLower(tea.StringValue(sdkErr.Code))
		return strings.Contains(code, "notfound") || strings.Contains(code, "not.found") || strings.Contains(code, "notexist")
	}
	return false
}

func parseCreateTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	layouts := []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02 15:04:05"}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func newToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return hex.EncodeToString(buf)
}
