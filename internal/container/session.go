package container

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const sessionIdleSeconds = 60

const sessionWatchdogScript = `idle=0
limit="${DOPPEL_INTERNAL_SESSION_IDLE:-60}"
while [ "$idle" -lt "$limit" ]; do
  sleep 2
  busy=0
  for s in /proc/[0-9]*/status; do
    pid="${s#/proc/}"
    pid="${pid%/status}"
    [ "$pid" = 1 ] && continue
    while IFS= read -r line; do
      case "$line" in
        PPid:*)
          ppid="${line#PPid:}"
          ppid="${ppid#"${ppid%%[!	 ]*}"}"
          [ "$ppid" = 0 ] && busy=1
          break
          ;;
      esac
    done < "$s" 2>/dev/null || true
    [ "$busy" = 1 ] && break
  done
  if [ "$busy" = 1 ]; then
    idle=0
  else
    idle=$((idle + 2))
  fi
done
`

const sessionCancelScript = `tok="$1"
sig="$2"
for e in /proc/[0-9]*/environ; do
  pid="${e#/proc/}"
  pid="${pid%/environ}"
  [ "$pid" = 1 ] && continue
  [ "$pid" = "$$" ] && continue
  if tr '\0' '\n' < "$e" 2>/dev/null | grep -Fxq "DOPPEL_INTERNAL_EXEC_ID=$tok"; then
    kill "-$sig" "$pid" 2>/dev/null || true
  fi
done
`

type dockerContainerInspect struct {
	ID    string `json:"Id"`
	Image string `json:"Image"`
	State struct {
		Status  string `json:"Status"`
		Running bool   `json:"Running"`
	} `json:"State"`
}

type dockerExecCreateRequest struct {
	AttachStdout bool     `json:"AttachStdout"`
	AttachStderr bool     `json:"AttachStderr"`
	AttachStdin  bool     `json:"AttachStdin"`
	Tty          bool     `json:"Tty"`
	User         string   `json:"User,omitempty"`
	WorkingDir   string   `json:"WorkingDir,omitempty"`
	Env          []string `json:"Env,omitempty"`
	Cmd          []string `json:"Cmd"`
}

type dockerExecStartRequest struct {
	Detach bool `json:"Detach"`
	Tty    bool `json:"Tty"`
}

type dockerExecInspect struct {
	ID       string `json:"ID"`
	Running  bool   `json:"Running"`
	ExitCode int    `json:"ExitCode"`
}

func sessionEnabled() bool {
	return os.Getenv("DOPPEL_RUNTIME_SESSION") == "1"
}

type sessionKeyPayload struct {
	Version     int           `json:"v"`
	ImageID     string        `json:"image_id"`
	UID         int           `json:"uid"`
	GID         int           `json:"gid"`
	NeedsPasswd bool          `json:"needs_passwd"`
	DirectExec  bool          `json:"direct_exec"`
	Init        bool          `json:"init"`
	NetworkMode string        `json:"network_mode"`
	Mounts      []dockerMount `json:"mounts"`
	Env         []string      `json:"env"`
}

func sessionContainerName(imageID string, spec dockerRunSpec, directExec bool) string {
	mounts := make([]dockerMount, len(spec.mounts))
	copy(mounts, spec.mounts)
	slices.SortFunc(mounts, func(a, b dockerMount) int {
		if a.Source != b.Source {
			return strings.Compare(a.Source, b.Source)
		}
		if a.Target != b.Target {
			return strings.Compare(a.Target, b.Target)
		}
		if a.ReadOnly != b.ReadOnly {
			if a.ReadOnly {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Type, b.Type)
	})

	env := make([]string, 0, len(spec.env))
	for _, entry := range spec.env {
		if strings.HasPrefix(entry, "DOPPEL_INTERNAL_HOST_PID=") {
			continue
		}
		if directExec && strings.HasPrefix(entry, "HOME=") {
			continue
		}
		env = append(env, entry)
	}
	slices.Sort(env)

	payload := sessionKeyPayload{
		Version:     1,
		ImageID:     imageID,
		UID:         spec.uid,
		GID:         spec.gid,
		NeedsPasswd: spec.needsPasswd,
		DirectExec:  directExec,
		Init:        true,
		NetworkMode: "none",
		Mounts:      mounts,
		Env:         env,
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return "doppel-sess-" + hex.EncodeToString(sum[:12])
}

func (c *dockerClient) inspectContainer(ctx context.Context, nameOrID string) (dockerContainerInspect, error) {
	resp, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(nameOrID)+"/json", nil)
	if err != nil {
		return dockerContainerInspect{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerContainerInspect{}, readDockerError(resp)
	}
	var info dockerContainerInspect
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return dockerContainerInspect{}, err
	}
	return info, nil
}

func (c *dockerClient) createExec(ctx context.Context, containerID string, reqBody dockerExecCreateRequest) (string, error) {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", payload)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", readDockerError(resp)
	}
	var created dockerCreateResponse
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return "", err
	}
	return created.ID, nil
}

func (c *dockerClient) startExecStream(ctx context.Context, execID string) (*hijackedStream, error) {
	payload, _ := json.Marshal(dockerExecStartRequest{Detach: false, Tty: false})
	return c.openHijackedPOST(ctx, "/exec/"+url.PathEscape(execID)+"/start", payload)
}

func (c *dockerClient) startExecDetached(ctx context.Context, execID string) error {
	payload, _ := json.Marshal(dockerExecStartRequest{Detach: true, Tty: false})
	resp, err := c.do(ctx, http.MethodPost, "/exec/"+url.PathEscape(execID)+"/start", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return readDockerError(resp)
}

func (c *dockerClient) inspectExec(ctx context.Context, execID string) (dockerExecInspect, error) {
	resp, err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(execID)+"/json", nil)
	if err != nil {
		return dockerExecInspect{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerExecInspect{}, readDockerError(resp)
	}
	var info dockerExecInspect
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return dockerExecInspect{}, err
	}
	return info, nil
}

func ensureSessionContainer(ctx context.Context, client *dockerClient, img dockerImageInfo, spec dockerRunSpec, name string) (string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		info, err := client.inspectContainer(ctx, name)
		if err == nil {
			if info.Image == img.ID {
				if info.State.Running {
					return info.ID, nil
				}
				if info.State.Status == "created" {
					if err := client.startContainer(ctx, info.ID); err == nil {
						return info.ID, nil
					}
				}
			}
			_ = client.removeContainer(info.ID, 10*time.Second)
		} else {
			var apiErr *dockerAPIError
			if !errors.As(err, &apiErr) || apiErr.statusCode != http.StatusNotFound {
				return "", err
			}
		}

		initTrue := true
		env := buildContainerEnv(spec.env, spec.hostPID, spec.uid, spec.gid, true)
		env = append(env, "DOPPEL_INTERNAL_SESSION_IDLE="+strconv.Itoa(sessionIdleSeconds))
		createReq := dockerContainerCreateRequest{
			Image:       spec.image,
			User:        strconv.Itoa(spec.uid) + ":" + strconv.Itoa(spec.gid),
			Entrypoint:  []string{"/bin/sh", "-c"},
			Cmd:         []string{sessionWatchdogScript},
			Env:         env,
			WorkingDir:  spec.codeDir,
			Tty:         false,
			HostConfig: dockerHostConfig{
				NetworkMode: "none",
				AutoRemove:  true,
				Init:        &initTrue,
				Mounts:      spec.mounts,
			},
		}
		id, err := client.createContainer(ctx, name, createReq)
		if err != nil {
			var apiErr *dockerAPIError
			if errors.As(err, &apiErr) && apiErr.statusCode == http.StatusConflict {
				continue
			}
			return "", err
		}
		if err := client.startContainer(ctx, id); err != nil {
			_ = client.removeContainer(id, 10*time.Second)
			var apiErr *dockerAPIError
			if errors.As(err, &apiErr) && (apiErr.statusCode == http.StatusNotFound || apiErr.statusCode == http.StatusConflict) {
				continue
			}
			return "", err
		}
		return id, nil
	}
	return "", fmt.Errorf("could not prepare reusable container %s", name)
}

func runViaSession(ctx context.Context, client *dockerClient, img dockerImageInfo, spec dockerRunSpec, stdout, stderr io.Writer) (int, error) {
	name := sessionContainerName(img.ID, spec, true)
	for attempt := 0; attempt < 2; attempt++ {
		containerID, err := ensureSessionContainer(ctx, client, img, spec, name)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return runOneShotViaAPI(ctx, client, spec, true, stdout, stderr)
		}
		code, retry, err := execInSession(ctx, client, containerID, spec, stdout, stderr)
		if retry && attempt == 0 && ctx.Err() == nil {
			_ = client.removeContainer(containerID, 5*time.Second)
			continue
		}
		return code, err
	}
	return runOneShotViaAPI(ctx, client, spec, true, stdout, stderr)
}

func execInSession(ctx context.Context, client *dockerClient, containerID string, spec dockerRunSpec, stdout, stderr io.Writer) (int, bool, error) {
	tokenBytes := make([]byte, 12)
	if _, err := rand.Read(tokenBytes); err != nil {
		return 0, false, err
	}
	execToken := hex.EncodeToString(tokenBytes)

	cmd := make([]string, 0, len(spec.args)+1)
	cmd = append(cmd, directDoppelBinary)
	cmd = append(cmd, spec.args...)

	env := buildContainerEnv(spec.env, spec.hostPID, spec.uid, spec.gid, true)
	env = append(env, "DOPPEL_INTERNAL_EXEC_ID="+execToken)

	execID, err := client.createExec(ctx, containerID, dockerExecCreateRequest{
		AttachStdout: true,
		AttachStderr: true,
		Tty:          false,
		User:         strconv.Itoa(spec.uid) + ":" + strconv.Itoa(spec.gid),
		WorkingDir:   spec.codeDir,
		Env:          env,
		Cmd:          cmd,
	})
	if err != nil {
		var apiErr *dockerAPIError
		if errors.As(err, &apiErr) && (apiErr.statusCode == http.StatusNotFound || apiErr.statusCode == http.StatusConflict) {
			return 0, true, err
		}
		if ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		return 0, false, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	stream, err := client.startExecStream(ctx, execID)
	if err != nil {
		var apiErr *dockerAPIError
		if errors.As(err, &apiErr) && (apiErr.statusCode == http.StatusNotFound || apiErr.statusCode == http.StatusConflict) {
			return 0, true, err
		}
		if ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		return 0, false, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	var diagnostic captureDiagnostic
	errOut := stderr
	if errOut == nil {
		errOut = io.Discard
	}
	errWriter := io.MultiWriter(errOut, &diagnostic)
	outWriter := stdout
	if outWriter == nil {
		outWriter = io.Discard
	}

	streamDone := make(chan error, 1)
	go func() {
		err := demuxDockerStream(stream.reader, outWriter, errWriter)
		_ = stream.Close()
		streamDone <- err
	}()

	stopCancel := make(chan struct{})
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		select {
		case <-ctx.Done():
			signalSessionExec(client, containerID, spec.uid, spec.gid, execToken, "TERM")
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-stopCancel:
				timer.Stop()
			case <-timer.C:
				signalSessionExec(client, containerID, spec.uid, spec.gid, execToken, "KILL")
			}
		case <-stopCancel:
		}
	}()

	var timedOut bool
	select {
	case <-streamDone:
	case <-ctx.Done():
		timer := time.NewTimer(25 * time.Second)
		select {
		case <-streamDone:
			timer.Stop()
		case <-timer.C:
			timedOut = true
			_ = stream.Close()
			<-streamDone
		}
	}
	close(stopCancel)
	<-stopDone

	if timedOut {
		return 0, false, ctx.Err()
	}

	inspectCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var info dockerExecInspect
	for i := 0; i < 50; i++ {
		info, err = client.inspectExec(inspectCtx, execID)
		if err != nil {
			if ctx.Err() != nil {
				return 0, false, ctx.Err()
			}
			return 0, false, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
		}
		if !info.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if info.Running {
		if ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		return 0, false, fmt.Errorf("isolated runtime failed: exec did not finish")
	}
	if info.ExitCode >= 0 && info.ExitCode <= 2 {
		return info.ExitCode, false, nil
	}
	if ctx.Err() != nil {
		return 0, false, ctx.Err()
	}
	return 0, false, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %s: exit status %d", strings.TrimSpace(diagnostic.String()), info.ExitCode)
}

func signalSessionExec(client *dockerClient, containerID string, uid, gid int, execToken, sig string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	execID, err := client.createExec(ctx, containerID, dockerExecCreateRequest{
		User: strconv.Itoa(uid) + ":" + strconv.Itoa(gid),
		Cmd:  []string{"/bin/sh", "-c", sessionCancelScript, "sh", execToken, sig},
	})
	if err != nil {
		return
	}
	_ = client.startExecDetached(ctx, execID)
}
