package web

import (
	"net/http"
	"strings"

	"github.com/filebasement/filebasement/internal/store"
)

type remotesPage struct {
	basePage
	Remotes []*store.Remote
	Usage   map[int64]int
}

func (p *remotesPage) Base() *basePage { return &p.basePage }

func (s *Server) remotesIndex(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireUser(w, r); !ok {
		return
	}
	remotes, err := s.Store.ListRemotes(r.Context())
	if err != nil {
		s.Log.Error("list remotes", "error", err)
		http.Error(w, "could not load remotes", http.StatusInternalServerError)
		return
	}
	usage := map[int64]int{}
	for _, remote := range remotes {
		n, _ := s.Store.RemoteUsage(r.Context(), remote.ID)
		usage[remote.ID] = n
	}
	s.render(w, r, http.StatusOK, "remotes_index.html", &remotesPage{
		basePage: s.page(r, "Remotes", "remotes"),
		Remotes:  remotes,
		Usage:    usage,
	})
}

type remoteFormPage struct {
	basePage
	Remote      *store.Remote
	IsNew       bool
	Error       string
	HasKey      bool
	HasPassword bool
}

func (p *remoteFormPage) Base() *basePage { return &p.basePage }

func (s *Server) remoteNew(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	s.render(w, r, http.StatusOK, "remote_form.html", &remoteFormPage{
		basePage: s.page(r, "New remote", "remotes"),
		Remote:   &store.Remote{Port: 22, AuthType: "key"},
		IsNew:    true,
	})
}

func (s *Server) remoteEdit(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	remote, err := s.Store.RemoteByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This remote does not exist.")
		return
	}
	s.render(w, r, http.StatusOK, "remote_form.html", &remoteFormPage{
		basePage:    s.page(r, "Edit "+remote.Name, "remotes"),
		Remote:      remote,
		HasKey:      remote.PrivateKey != "",
		HasPassword: remote.Password != "",
	})
}

func (s *Server) remoteCreate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	_ = r.ParseForm()
	in, problems := s.remoteInputFromForm(r)
	if len(problems) > 0 {
		s.redirect(w, r, "/remotes/new", "error", strings.Join(problems, " "))
		return
	}
	in.CreatedBy = user.ID
	remote, err := s.Store.CreateRemote(r.Context(), in)
	if err != nil {
		s.redirect(w, r, "/remotes/new", "error", "Could not save the remote: "+err.Error())
		return
	}
	s.audit(r, "remote.create", "remote", itoa64(remote.ID), "Created remote "+remote.Name+" ("+remote.Address()+")")
	s.redirect(w, r, "/remotes", "success", "Remote \""+remote.Name+"\" saved.")
}

func (s *Server) remoteUpdate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	remote, err := s.Store.RemoteByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This remote does not exist.")
		return
	}
	_ = r.ParseForm()
	in, problems := s.remoteInputFromForm(r)
	if len(problems) > 0 {
		s.redirect(w, r, "/remotes/"+itoa64(remote.ID)+"/edit", "error", strings.Join(problems, " "))
		return
	}
	if err := s.Store.UpdateRemote(r.Context(), remote.ID, in); err != nil {
		s.redirect(w, r, "/remotes/"+itoa64(remote.ID)+"/edit", "error", "Could not save the remote: "+err.Error())
		return
	}
	s.audit(r, "remote.update", "remote", itoa64(remote.ID), "Updated remote "+remote.Name)
	s.redirect(w, r, "/remotes", "success", "Remote saved.")
}

func (s *Server) remoteDelete(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if !s.requireWrite(w, r, user) {
		return
	}
	remote, err := s.Store.RemoteByID(r.Context(), pathID(r, "id"))
	if err != nil {
		s.notFound(w, r, "This remote does not exist.")
		return
	}
	used, _ := s.Store.RemoteUsage(r.Context(), remote.ID)
	if used > 0 {
		s.redirect(w, r, "/remotes", "error", "This remote is used by "+itoa64(int64(used))+" sync job(s). Reassign them first.")
		return
	}
	if err := s.Store.DeleteRemote(r.Context(), remote.ID); err != nil {
		s.redirect(w, r, "/remotes", "error", "Could not delete the remote.")
		return
	}
	s.audit(r, "remote.delete", "remote", itoa64(remote.ID), "Deleted remote "+remote.Name)
	s.redirect(w, r, "/remotes", "success", "Remote deleted.")
}

// remoteInputFromForm validates and seals the credentials.
func (s *Server) remoteInputFromForm(r *http.Request) (store.RemoteInput, []string) {
	in := store.RemoteInput{
		Name:        trimmed(r.PostForm, "name"),
		Description: trimmed(r.PostForm, "description"),
		Host:        trimmed(r.PostForm, "host"),
		Port:        intParam(r.PostForm, "port", 22),
		Username:    trimmed(r.PostForm, "username"),
		AuthType:    defaultString(trimmed(r.PostForm, "auth_type"), "key"),
		Path:        trimmed(r.PostForm, "path"),
		ClearSecret: boolField(r.PostForm, "clear_secret"),
	}

	var problems []string
	if in.Name == "" {
		problems = append(problems, "A name is required.")
	}
	if in.Host == "" {
		problems = append(problems, "The host is required.")
	}
	if in.Username == "" {
		problems = append(problems, "The SSH user is required.")
	}
	if in.Port <= 0 || in.Port > 65535 {
		in.Port = 22
	}
	switch in.AuthType {
	case "key", "password", "agent":
	default:
		in.AuthType = "key"
	}

	if key := strings.TrimSpace(r.PostFormValue("private_key")); key != "" {
		sealed, err := s.Box.Seal(key)
		if err != nil {
			problems = append(problems, "Could not encrypt the SSH key: "+err.Error())
		} else {
			in.PrivateKey = sealed
		}
	}
	if password := r.PostFormValue("password"); password != "" {
		sealed, err := s.Box.Seal(password)
		if err != nil {
			problems = append(problems, "Could not encrypt the password: "+err.Error())
		} else {
			in.Password = sealed
		}
	}
	if in.AuthType == "key" && in.PrivateKey == "" && in.ClearSecret {
		in.PrivateKey = ""
	}
	return in, problems
}
