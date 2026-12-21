package memory

import (
	"cmp"
	"context"
	"sort"
	"strings"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func userPkgKey(userID, pkgID string) string {
	return userID + "\x00" + pkgID
}

func wsPkgSyncKey(wsID, pkgID string) string {
	return wsID + "\x00" + pkgID
}

func (s *Store) ListUserPackages(ctx context.Context, userID string) ([]seams.UserPackage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.UserPackage
	for _, pkg := range s.userPackages {
		if pkg.UserID == userID || strings.EqualFold(pkg.Scope, "GLOBAL") {
			out = append(out, pkg)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		iOwn := out[i].UserID == userID
		jOwn := out[j].UserID == userID
		if iOwn != jOwn {
			return iOwn
		}
		return out[i].PackageID < out[j].PackageID
	})
	return out, nil
}

func (s *Store) GetUserPackage(ctx context.Context, userID, packageID string) (*seams.UserPackage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if pkg, ok := s.userPackages[userPkgKey(userID, packageID)]; ok {
		cp := pkg
		return &cp, nil
	}
	for _, pkg := range s.userPackages {
		if pkg.PackageID == packageID && strings.EqualFold(pkg.Scope, "GLOBAL") {
			cp := pkg
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) UpsertUserPackage(ctx context.Context, pkg seams.UserPackage) (*seams.UserPackage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	pkg.Kind = cmp.Or(strings.ToUpper(strings.TrimSpace(pkg.Kind)), "SKILL_PACK")
	pkg.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(pkg.Scope)), "USER")
	pkg.Version = cmp.Or(strings.TrimSpace(pkg.Version), "latest")
	k := userPkgKey(pkg.UserID, pkg.PackageID)
	if prev, ok := s.userPackages[k]; ok {
		pkg.CreatedAt = prev.CreatedAt
	} else if pkg.CreatedAt.IsZero() {
		pkg.CreatedAt = now
	}
	pkg.UpdatedAt = now
	s.userPackages[k] = pkg
	cp := pkg
	return &cp, nil
}

func (s *Store) DeleteUserPackage(ctx context.Context, userID, packageID string, isAdmin bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := userPkgKey(userID, packageID)
	if pkg, ok := s.userPackages[k]; ok {
		if strings.EqualFold(pkg.Scope, "GLOBAL") && !isAdmin {
			return seams.ErrForbidden
		}
		delete(s.userPackages, k)
		return nil
	}
	if isAdmin {
		for key, pkg := range s.userPackages {
			if pkg.PackageID == packageID && strings.EqualFold(pkg.Scope, "GLOBAL") {
				delete(s.userPackages, key)
				return nil
			}
		}
	}
	return seams.ErrNotFound
}

func (s *Store) UpsertWorkspacePackageSync(ctx context.Context, sync seams.WorkspacePackageSync) (*seams.WorkspacePackageSync, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, ok := s.workspaces[sync.WorkspaceID]
	if !ok || ws.UserID != sync.UserID {
		return nil, seams.ErrNotFound
	}
	sync.Status = cmp.Or(strings.ToUpper(strings.TrimSpace(sync.Status)), "PENDING")
	sync.UpdatedAt = s.currentTime()
	s.wsPackageSyncs[wsPkgSyncKey(sync.WorkspaceID, sync.PackageID)] = sync
	cp := sync
	return &cp, nil
}

func (s *Store) ListWorkspacePackageSyncs(ctx context.Context, userID, workspaceID string) ([]seams.WorkspacePackageSync, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.WorkspacePackageSync
	for _, st := range s.wsPackageSyncs {
		if st.UserID != userID {
			continue
		}
		if workspaceID != "" && st.WorkspaceID != workspaceID {
			continue
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WorkspaceID != out[j].WorkspaceID {
			return out[i].WorkspaceID < out[j].WorkspaceID
		}
		return out[i].PackageID < out[j].PackageID
	})
	return out, nil
}

func (s *Store) DeleteWorkspacePackageSyncByPackage(ctx context.Context, userID, packageID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, st := range s.wsPackageSyncs {
		if st.UserID == userID && st.PackageID == packageID {
			delete(s.wsPackageSyncs, k)
		}
	}
	return nil
}

func (s *Store) DeleteSkillsByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted int64
	for id, sk := range s.skills {
		if sk.PackageID != packageID {
			continue
		}
		if sk.OwnerUserID == userID || (isAdmin && sk.OwnerUserID == "") {
			delete(s.skills, id)
			delete(s.skillRevisions, id)
			for bk, b := range s.botSkills {
				if b.SkillID == id {
					delete(s.botSkills, bk)
				}
			}
			deleted++
		}
	}
	return deleted, nil
}

func (s *Store) DeleteMCPServersByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted int64
	for id, srv := range s.mcpServers {
		if srv.PackageID != packageID {
			continue
		}
		isGlobal := strings.EqualFold(srv.TenantScope, "GLOBAL")
		if (srv.UserID == userID && !isGlobal) || (isAdmin && (srv.UserID == userID || isGlobal)) {
			delete(s.mcpServers, id)
			delete(s.mcpToolCache, id)
			for bk, b := range s.botMCPs {
				if b.ServerID == id {
					delete(s.botMCPs, bk)
				}
			}
			deleted++
		}
	}
	return deleted, nil
}

func (s *Store) ListWorkspacesByUser(ctx context.Context, userID string) ([]seams.Workspace, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Workspace
	for _, ws := range s.workspaces {
		if ws.UserID == userID {
			out = append(out, *ws)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}
