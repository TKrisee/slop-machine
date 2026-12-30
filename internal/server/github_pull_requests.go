package server

import (
	"context"
	"errors"

	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/store"
)

// GitHubPullRequests reads and updates pull requests with the token from the
// GitHub MCP device sign-in. It is never given to an agent.
func (o *MCPOAuth) GitHubPullRequests() githubpr.Service {
	return githubpr.New(githubMCPURL, o.GitHubToken)
}

// GitHubToken is that token, or "" without a sign-in. The app also downloads
// releases of private repositories with it.
func (o *MCPOAuth) GitHubToken(ctx context.Context) (string, error) {
	id, err := o.database.MCPSignedInServer(ctx, githubMCPURL)
	if err != nil {
		return "", exceptSignIn(err)
	}
	token, err := o.refresh(ctx, id, githubMCPURL)
	if err != nil || token == nil {
		return "", exceptSignIn(err)
	}
	return token.AccessToken, nil
}

// exceptSignIn leaves out that the operator has to sign in.
func exceptSignIn(err error) error {
	if errors.Is(err, store.ErrMCPSignInRequired) || errors.Is(err, errMCPOAuth) {
		return nil
	}
	return err
}
