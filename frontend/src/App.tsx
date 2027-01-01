import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { Dispatch, FormEvent, RefObject, SetStateAction } from 'react';
import { ChooseFolder, CreateConfig, FixDocker, GetHeadlessAPIStatus, GetProjectDetails, GetProjectGitBranchState, GetProjectStatus, GetWorkspace, RunProject, StartHeadlessAPI, StopHeadlessAPI, StopProject, SyncProjectGitBranchesWithLatestMain, SyncProjectGitWithMain, SwitchProjectGitBranch, TerminatePortOwnerAndRun } from '../wailsjs/go/main/ProjectManager';
import { EventsOn } from '../wailsjs/runtime/runtime';
import { Icon } from './icons';
import type { CreateProjectInput, GitBranchState, ProcessIdentity, Project, ProjectDetails, ProjectLogEvent, ProjectStateEvent, ServiceRuntimeStatus, WorkspaceState } from './types';
import { JobsView } from './JobsView';
import './App.css';

type GlobalBusyAction = 'folder' | 'config' | null;
type ServiceAction = 'run' | 'stop' | 'terminate';
type ServiceStatus = ServiceRuntimeStatus;
type HeadlessAPIAction = 'checking' | 'start' | 'stop' | null;
type HeadlessAPIStatus = { running: boolean; address: string; error?: string };
const projectLogEventName = 'project:log';
const projectStateEventName = 'project:state';
const workspaceChangedEventName = 'workspace:changed';

const emptyWorkspace: WorkspaceState = { folder: '', needsConfig: false, projects: [] };

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function workspaceWarningMessages(workspace: WorkspaceState): string[] {
  const warnings = (workspace as WorkspaceState & { warnings?: unknown }).warnings;
  return Array.isArray(warnings) ? warnings.filter((warning): warning is string => typeof warning === 'string') : [];
}

function folderName(path: string): string {
  const clean = path.replace(/[\\/]+$/, '');
  return clean.split(/[\\/]/).pop() || path;
}

function displayFolderPath(path: string): string {
  const clean = path.replace(/[\\/]+$/, '');
  const parts = clean.split(/[\\/]/).filter(Boolean);
  const separator = clean.includes('\\') ? '\\' : '/';
  const suffix = parts.slice(-3).join(separator);
  return parts.length > 3 ? `…${separator}${suffix}` : path;
}

function sameFolder(left: string, right: string): boolean {
  const normalize = (path: string) => path.replace(/[\\/]+$/, '').replace(/\\/g, '/');
  const normalizedLeft = normalize(left);
  const normalizedRight = normalize(right);
  if (normalizedLeft === normalizedRight) return true;
  return /^[a-z]:\//i.test(normalizedLeft) && /^[a-z]:\//i.test(normalizedRight)
    && normalizedLeft.toLowerCase() === normalizedRight.toLowerCase();
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function appendLogEvent(details: ProjectDetails, event: ProjectLogEvent): ProjectDetails {
  if (event.logSize <= details.logSize) return details;
  return { ...details, logLines: [...details.logLines, event.line].slice(-250), logSize: event.logSize };
}

const ansiControlSequence = /\u001B(?:\[[0-?]*[ -/]*[@-~]|\][^\u0007]*(?:\u0007|\u001B\\)|[PX^_][\s\S]*?\u001B\\)|\u009B[0-?]*[ -/]*[@-~]/g;

function displayLogLine(line: string): string {
  return line.replace(ansiControlSequence, '');
}

function App() {
  const [activeView, setActiveView] = useState<'projects' | 'jobs'>('projects');
  const [workspace, setWorkspace] = useState<WorkspaceState>(emptyWorkspace);
  const [workspaceHydrating, setWorkspaceHydrating] = useState(true);
  const [workspaceWarnings, setWorkspaceWarnings] = useState<string[]>([]);
  const [selectedServiceId, setSelectedServiceId] = useState('');
  const selectedServiceRef = useRef('');
  const workspaceHydrationRef = useRef<Promise<WorkspaceState> | null>(null);
  const workspaceChangeVersion = useRef(0);
  const [setupOpen, setSetupOpen] = useState(false);
  const [serviceStatuses, setServiceStatuses] = useState<Record<string, ServiceStatus>>({});
  const [serviceActions, setServiceActions] = useState<Record<string, ServiceAction>>({});
  const serviceStateVersions = useRef<Record<string, number>>({});
  const [details, setDetails] = useState<ProjectDetails | null>(null);
  const [busyAction, setBusyAction] = useState<GlobalBusyAction>(null);
  const [dockerFixing, setDockerFixing] = useState(false);
  const [headlessAPIStatus, setHeadlessAPIStatus] = useState<HeadlessAPIStatus | null>(null);
  const [headlessAPIAction, setHeadlessAPIAction] = useState<HeadlessAPIAction>('checking');
  const [headlessAPIError, setHeadlessAPIError] = useState('');
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [portConflict, setPortConflict] = useState<ProcessIdentity | null>(null);
  const [portConflictServiceId, setPortConflictServiceId] = useState('');
  const [conflictError, setConflictError] = useState('');
  const [followLogs, setFollowLogs] = useState(true);
  const [form, setForm] = useState<CreateProjectInput>({ cwd: '.', run: 'go run .', port: '' });
  const logScreenRef = useRef<HTMLDivElement>(null);

  const refreshDetails = useCallback(async (serviceId: string, isCurrent: () => boolean = () => selectedServiceRef.current === serviceId) => {
    const stateVersion = serviceStateVersions.current[serviceId] ?? 0;
    const next = await GetProjectDetails(serviceId);
    if ((serviceStateVersions.current[serviceId] ?? 0) === stateVersion) {
      setServiceStatuses((current) => ({ ...current, [serviceId]: { running: next.running, pid: next.pid, portOwner: next.portOwner } }));
    }
    if (!isCurrent()) return next;
    setDetails((current) => {
      if (current?.serviceId === serviceId && current.logSize > next.logSize) {
        return { ...next, logLines: current.logLines, logSize: current.logSize };
      }
      return next;
    });
    return next;
  }, []);

  const serviceEntries = useMemo(
    () => workspace.projects.flatMap((project) => project.services.map((service) => ({ project, service }))),
    [workspace.projects],
  );
  const selectedEntry = useMemo(
    () => serviceEntries.find((entry) => entry.service.id === selectedServiceId) ?? null,
    [serviceEntries, selectedServiceId],
  );
  const selectedProject = selectedEntry?.project ?? null;
  const selected = selectedEntry?.service ?? null;

  useEffect(() => {
    let cancelled = false;
    for (const { service } of serviceEntries) {
      const serviceId = service.id;
      const stateVersion = serviceStateVersions.current[serviceId] ?? 0;
      void GetProjectStatus(serviceId).then((status) => {
        if (cancelled || (serviceStateVersions.current[serviceId] ?? 0) !== stateVersion) return;
        setServiceStatuses((current) => ({
          ...current,
          [serviceId]: { running: status.running, pid: status.pid, portOwner: status.portOwner },
        }));
      }).catch(() => {});
    }
    return () => { cancelled = true; };
  }, [serviceEntries]);

  const selectServiceId = useCallback((serviceId: string) => {
    selectedServiceRef.current = serviceId;
    setSelectedServiceId(serviceId);
  }, []);

  const refreshHeadlessAPIStatus = useCallback(async () => {
    setHeadlessAPIAction('checking');
    try {
      const next = await GetHeadlessAPIStatus();
      setHeadlessAPIStatus(next);
      setHeadlessAPIError(next.error || '');
    } catch (caught) {
      setHeadlessAPIStatus(null);
      setHeadlessAPIError('Unable to read headless API status: ' + errorMessage(caught));
    } finally {
      setHeadlessAPIAction((current) => current === 'checking' ? null : current);
    }
  }, []);

  useEffect(() => {
    void refreshHeadlessAPIStatus();
  }, [refreshHeadlessAPIStatus]);

  useEffect(() => {
    let cancelled = false;
    const version = workspaceChangeVersion.current;
    workspaceHydrationRef.current ??= Promise.resolve().then(() => GetWorkspace());

    void workspaceHydrationRef.current.then((restored) => {
      if (cancelled || workspaceChangeVersion.current !== version) return;
      const firstServiceId = restored.projects.flatMap((project) => project.services)[0]?.id ?? '';
      setWorkspace(restored);
      setWorkspaceWarnings(workspaceWarningMessages(restored));
      setSetupOpen(restored.needsConfig && !firstServiceId);
      selectServiceId(firstServiceId);
    }).catch((caught) => {
      if (cancelled || workspaceChangeVersion.current !== version) return;
      setError(`Unable to restore saved projects: ${errorMessage(caught)}`);
    }).finally(() => {
      if (!cancelled) setWorkspaceHydrating(false);
    });

    return () => { cancelled = true; };
  }, [selectServiceId]);

  useEffect(() => {
    let cancelled = false;
    const unsubscribe = EventsOn(workspaceChangedEventName, (folder: string) => {
      const version = ++workspaceChangeVersion.current;
      void GetWorkspace().then((next) => {
        if (cancelled || workspaceChangeVersion.current !== version) return;

        setWorkspaceHydrating(false);
        setWorkspace(next);
        setWorkspaceWarnings(workspaceWarningMessages(next));
        setSetupOpen(next.needsConfig);
        setPortConflict(null);
        setPortConflictServiceId('');
        setConflictError('');

        const targetFolder = folder || next.folder;
        const previousServiceId = selectedServiceRef.current;
        const loadedProject = next.projects.find((project) =>
          sameFolder(project.folder, targetFolder) || sameFolder(project.id, targetFolder));
        const loadedServiceIds = loadedProject?.services.map((service) => service.id) ?? [];
        const serviceStillExists = next.projects.some((project) =>
          project.services.some((service) => service.id === previousServiceId));
        const firstServiceId = next.projects.flatMap((project) => project.services)[0]?.id ?? '';
        let nextServiceId = serviceStillExists ? previousServiceId : firstServiceId;

        if (next.needsConfig) {
          nextServiceId = '';
          setForm({ cwd: '.', run: 'go run .', port: '' });
        } else if (loadedServiceIds.length > 0) {
          nextServiceId = loadedServiceIds.includes(previousServiceId)
            ? previousServiceId
            : loadedServiceIds[0];
        }

        if (nextServiceId !== previousServiceId) setDetails(null);
        selectServiceId(nextServiceId);
        if (nextServiceId && nextServiceId === previousServiceId) {
          void refreshDetails(nextServiceId).catch((caught) => setError(errorMessage(caught)));
        }
        setError('');
      }).catch((caught) => {
        if (!cancelled && workspaceChangeVersion.current === version) {
          setError(`Unable to refresh projects loaded through the API: ${errorMessage(caught)}`);
        }
      });
    });

    return () => {
      cancelled = true;
      unsubscribe();
    };
  }, [refreshDetails, selectServiceId]);

  const setServiceAction = (serviceId: string, action: ServiceAction | null) => {
    setServiceActions((current) => {
      const next = { ...current };
      if (action) next[serviceId] = action;
      else delete next[serviceId];
      return next;
    });
  };

  const chooseFolder = useCallback(async () => {
    setBusyAction('folder');
    setError('');
    setNotice('');
    try {
      const result = await ChooseFolder();
      if (!result) return;
      setActiveView('projects');
      workspaceChangeVersion.current += 1;
      setWorkspaceHydrating(false);
      setWorkspace(result);
      setWorkspaceWarnings(workspaceWarningMessages(result));
      setSetupOpen(result.needsConfig);
      setPortConflict(null);
      setPortConflictServiceId('');
      setConflictError('');
      const previousServiceId = selectedServiceRef.current;
      const addedProject = result.projects.find((project) => sameFolder(project.folder, result.folder) || sameFolder(project.id, result.folder));
      const addedProjectServiceIds = addedProject?.services.map((service) => service.id) ?? [];
      const serviceStillExists = result.projects.some((project) => project.services.some((service) => service.id === previousServiceId));
      const firstServiceId = result.projects.flatMap((project) => project.services)[0]?.id ?? '';
      let nextServiceId = serviceStillExists ? previousServiceId : firstServiceId;
      if (result.needsConfig) {
        nextServiceId = '';
        setForm({ cwd: '.', run: 'go run .', port: '' });
      } else if (addedProjectServiceIds.length) {
        nextServiceId = addedProjectServiceIds.includes(previousServiceId) ? previousServiceId : addedProjectServiceIds[0];
      }
      if (nextServiceId !== selectedServiceRef.current) setDetails(null);
      selectServiceId(nextServiceId);
      if (nextServiceId && nextServiceId === previousServiceId) {
        void refreshDetails(nextServiceId).catch((caught) => setError(errorMessage(caught)));
      }
    } catch (caught) {
      setError(errorMessage(caught));
    } finally {
      setBusyAction(null);
    }
  }, [refreshDetails, selectServiceId]);

  useEffect(() => EventsOn(projectStateEventName, (event: ProjectStateEvent) => {
    const stateVersion = (serviceStateVersions.current[event.serviceId] ?? 0) + 1;
    serviceStateVersions.current[event.serviceId] = stateVersion;
    setServiceStatuses((current) => ({
      ...current,
      [event.serviceId]: {
        running: event.running,
        pid: event.pid,
        portOwner: current[event.serviceId]?.portOwner,
      },
    }));
    void GetProjectStatus(event.serviceId).then((status) => {
      if ((serviceStateVersions.current[event.serviceId] ?? 0) !== stateVersion) return;
      setServiceStatuses((current) => ({
        ...current,
        [event.serviceId]: { running: status.running, pid: status.pid, portOwner: status.portOwner },
      }));
    }).catch(() => {});
  }), []);

  useEffect(() => {
    if (!selected) {
      setDetails(null);
      return;
    }
    const serviceId = selected.id;
    let cancelled = false;
    let latestSnapshot: ProjectDetails | null = null;
    const pendingEvents: ProjectLogEvent[] = [];
    const unsubscribe = EventsOn(projectLogEventName, (event: ProjectLogEvent) => {
      if (cancelled || selectedServiceRef.current !== serviceId || event.serviceId !== serviceId) return;
      if (!latestSnapshot) {
        pendingEvents.push(event);
        return;
      }
      latestSnapshot = appendLogEvent(latestSnapshot, event);
      setDetails((current) => {
        if (!current || current.serviceId !== event.serviceId) return current;
        return appendLogEvent(current, event);
      });
    });
    const unsubscribeState = EventsOn(projectStateEventName, (event: ProjectStateEvent) => {
      if (cancelled || selectedServiceRef.current !== serviceId || event.serviceId !== serviceId) return;
      void refreshDetails(serviceId, () => !cancelled && selectedServiceRef.current === serviceId).then(() => {
        if (!cancelled) setError('');
      }).catch((caught) => {
        if (!cancelled) setError(errorMessage(caught));
      });
    });
    void refreshDetails(serviceId, () => !cancelled && selectedServiceRef.current === serviceId).then((initial) => {
      if (cancelled) return;
      latestSnapshot = pendingEvents
        .filter((event) => event.logSize > initial.logSize)
        .sort((left, right) => left.logSize - right.logSize)
        .reduce(appendLogEvent, initial);
      pendingEvents.length = 0;
      setDetails(latestSnapshot);
      setError('');
    }).catch((caught) => {
      if (!cancelled) setError(errorMessage(caught));
    });
    return () => {
      cancelled = true;
      unsubscribe();
      unsubscribeState();
    };
  }, [selected?.id, refreshDetails]);

  useEffect(() => {
    const logScreen = logScreenRef.current;
    if (followLogs && logScreen && details?.logLines.length) {
      logScreen.scrollTo({ top: logScreen.scrollHeight, behavior: 'smooth' });
    }
  }, [details?.logLines, followLogs]);

  useEffect(() => {
    if (!notice) return;
    const timer = window.setTimeout(() => setNotice(''), 3200);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const createConfig = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setBusyAction('config');
    setError('');
    try {
      const next = await CreateConfig(form);
      workspaceChangeVersion.current += 1;
      setWorkspaceHydrating(false);
      setWorkspace(next);
      setWorkspaceWarnings(workspaceWarningMessages(next));
      setSetupOpen(false);
      const createdProject = next.projects.find((project) => sameFolder(project.folder, next.folder) || sameFolder(project.id, next.folder));
      const nextServiceId = createdProject?.services[0]?.id ?? next.projects.flatMap((project) => project.services)[0]?.id ?? '';
      if (nextServiceId !== selectedServiceRef.current) setDetails(null);
      selectServiceId(nextServiceId);
      setNotice('nala.yml created');
    } catch (caught) {
      setError(errorMessage(caught));
    } finally {
      setBusyAction(null);
    }
  };

  const runService = async () => {
    if (!selected) return;
    const serviceId = selected.id;
    const serviceName = selected.name;
    const projectName = selectedProject?.name ?? 'project';
    setServiceAction(serviceId, 'run');
    setError('');
    setNotice('');
    try {
      const result = await RunProject(serviceId);
      if (result.portOwner) {
        if (selectedServiceRef.current === serviceId) {
          setConflictError('');
          setPortConflictServiceId(serviceId);
          setPortConflict(result.portOwner);
        }
      } else if (result.started) {
        if (selectedServiceRef.current === serviceId) setNotice(`Started ${projectName} / ${serviceName}`);
        await refreshDetails(serviceId);
      }
    } catch (caught) {
      const message = errorMessage(caught);
      if (message.toLowerCase().includes('already running')) {
        try {
          const current = await refreshDetails(serviceId);
          if (current.running) {
            if (selectedServiceRef.current === serviceId) {
              setError('');
              setNotice(`${projectName} / ${serviceName} is already running`);
            }
            return;
          }
        } catch (refreshError) {
          if (selectedServiceRef.current === serviceId) setError(errorMessage(refreshError));
          return;
        }
      }
      if (selectedServiceRef.current === serviceId) setError(message);
    } finally {
      setServiceAction(serviceId, null);
    }
  };

  const terminateAndRun = async () => {
    if (!selected || !portConflict || selected.id !== portConflictServiceId) return;
    const serviceId = selected.id;
    const serviceName = selected.name;
    const projectName = selectedProject?.name ?? 'project';
    setServiceAction(serviceId, 'terminate');
    setConflictError('');
    try {
      const result = await TerminatePortOwnerAndRun(serviceId, portConflict.pid, portConflict.createTime);
      if (result.started) {
        if (selectedServiceRef.current === serviceId) {
          setPortConflict(null);
          setPortConflictServiceId('');
          setNotice(`Started ${projectName} / ${serviceName}`);
        }
        await refreshDetails(serviceId);
      } else if (result.portOwner) {
        if (selectedServiceRef.current === serviceId) setPortConflict(result.portOwner);
      }
    } catch (caught) {
      if (selectedServiceRef.current === serviceId) setConflictError(errorMessage(caught));
    } finally {
      setServiceAction(serviceId, null);
    }
  };

  const stopService = async () => {
    if (!selected) return;
    const serviceId = selected.id;
    const serviceName = selected.name;
    const projectName = selectedProject?.name ?? 'project';
    setServiceAction(serviceId, 'stop');
    setError('');
    try {
      await StopProject(serviceId);
      await refreshDetails(serviceId);
      if (selectedServiceRef.current === serviceId) setNotice(`Stopped ${projectName} / ${serviceName}`);
    } catch (caught) {
      if (selectedServiceRef.current === serviceId) setError(errorMessage(caught));
    } finally {
      setServiceAction(serviceId, null);
    }
  };

  const fixDocker = async () => {
    setDockerFixing(true);
    setError('');
    setNotice('');
    try {
      await FixDocker();
      setNotice('Docker Desktop is ready.');
    } catch (caught) {
      setError(errorMessage(caught));
    } finally {
      setDockerFixing(false);
    }
  };

  const toggleHeadlessAPI = async () => {
    if (headlessAPIAction) return;
    if (!headlessAPIStatus) {
      await refreshHeadlessAPIStatus();
      return;
    }

    const wasRunning = headlessAPIStatus.running;
    setHeadlessAPIAction(wasRunning ? 'stop' : 'start');
    setHeadlessAPIError('');
    try {
      const next = wasRunning ? await StopHeadlessAPI() : await StartHeadlessAPI();
      setHeadlessAPIStatus(next);
      setHeadlessAPIError(next.error || '');
    } catch (caught) {
      const action = wasRunning ? 'stop' : 'start';
      setHeadlessAPIError('Unable to ' + action + ' the headless API: ' + errorMessage(caught));
      try {
        setHeadlessAPIStatus(await GetHeadlessAPIStatus());
      } catch {
        setHeadlessAPIStatus(null);
      }
    } finally {
      setHeadlessAPIAction(null);
    }
  };

  const selectService = (service: Project['services'][number]) => {
    setActiveView('projects');
    setSetupOpen(false);
    if (service.id === selectedServiceId) {
      setError('');
      setNotice('');
      void refreshDetails(service.id).catch((caught) => setError(errorMessage(caught)));
      return;
    }
    selectServiceId(service.id);
    setDetails(null);
    setError('');
    setNotice('');
    setPortConflict(null);
    setPortConflictServiceId('');
    setConflictError('');
  };

  const resumeSetup = () => {
    setActiveView('projects');
    setSetupOpen(true);
    selectServiceId('');
    setDetails(null);
    setError('');
    setNotice('');
    setPortConflict(null);
    setPortConflictServiceId('');
    setConflictError('');
  };

  const navigateHome = () => {
    setActiveView('projects');
    setSetupOpen(false);
    selectServiceId('');
    setDetails(null);
    setError('');
    setNotice('');
    setPortConflict(null);
    setPortConflictServiceId('');
    setConflictError('');
  };

  return (
    <div className="app-shell">
      <aside className="sidebar">
        <button className="brand-lockup" onClick={navigateHome} aria-label="Go to project overview" title="Project overview">
          <span className="brand-mark"><span /></span>
          <span className="brand-type"><strong>nala<span>ctrl</span></strong><small>LOCAL PROCESS DESK</small></span>
        </button>

        <nav className="main-view-nav" aria-label="Main views">
          <button type="button" className={`main-view-link${activeView === 'projects' ? ' is-current' : ''}`} onClick={() => setActiveView('projects')} aria-current={activeView === 'projects' ? 'page' : undefined}>
            <Icon name="folder" /><span>Projects</span>
          </button>
          <button type="button" className={`main-view-link${activeView === 'jobs' ? ' is-current' : ''}`} onClick={() => setActiveView('jobs')} aria-current={activeView === 'jobs' ? 'page' : undefined}>
            <Icon name="clock" /><span>Jobs</span>
          </button>
        </nav>

        <div className="project-nav-head">
          <span>PROJECTS</span>
          <span className="project-count">{workspaceHydrating ? 'Restoring…' : `${workspace.projects.length} ${workspace.projects.length === 1 ? 'project' : 'projects'}`}</span>
          <button className="add-project-button" onClick={chooseFolder} disabled={workspaceHydrating || busyAction === 'folder'} title="Add project folder" aria-label="Add project folder"><Icon name="folder-plus" /></button>
        </div>
        <nav className="project-list" aria-label="Configured projects">
          {workspace.projects.map((project) => {
            return (
              <section key={project.id} className="project-group" aria-label={`${project.name} project`}>
                <div className="project-group-head">
                  <span className="project-group-icon"><Icon name="folder" /></span>
                  <span className="project-group-copy"><strong>{project.name}</strong><small title={project.folder}>{displayFolderPath(project.folder)}</small></span>
                </div>
                <div className="project-services" role="group" aria-label={`${project.name} services`}>
                  {project.services.map((service) => {
                    const active = activeView === 'projects' && service.id === selectedServiceId;
                    const status = serviceStatuses[service.id] ?? (active && details ? { running: details.running, pid: details.pid, portOwner: details.portOwner } : null);
                    const serviceAction = serviceActions[service.id];
                    const portOwner = status?.portOwner ?? null;
                    const ownerMatchesService = portOwner?.managedProjectId === project.id && portOwner?.managedServiceId === service.id;
                    const portConflict = portOwner !== null && !ownerMatchesService;
                    const live = Boolean(status?.running || ownerMatchesService);
                    const livePID = status?.pid || (ownerMatchesService ? portOwner?.pid ?? 0 : 0);
                    const portOccupied = !live && portOwner !== null;
                    const stateLabel = serviceAction === 'run' ? 'STARTING' : serviceAction === 'stop' || serviceAction === 'terminate' ? 'STOPPING' : status ? (live ? portConflict ? 'RUNNING · PORT CONFLICT' : 'RUNNING' : portOccupied ? 'PORT IN USE' : 'STOPPED') : 'CHECKING';
                    return (
                      <button key={service.id} className={`project-item${active ? ' selected' : ''}`} onClick={() => selectService(service)} aria-current={active ? 'page' : undefined} aria-label={`${service.name}, ${stateLabel.toLowerCase()}${service.port ? `, port ${service.port}` : ''}`} title={`${project.folder} · ${service.name}`}>
                        <span className={`project-dot${live || portOccupied ? ' live' : ''}`} aria-hidden="true" />
                        <span className="project-item-copy">
                          <strong>{service.name}</strong>
                          <small>{service.port ? `PORT ${service.port}` : 'NO PORT CHECK'} · {stateLabel}</small>
                          {live && livePID > 0 && <small className="project-location">PID {livePID}</small>}
                          {portOwner && (portOccupied || portConflict) && <small className="project-location">{portOwner.name} · PID {portOwner.pid}</small>}
                        </span>
                        {active && <Icon className="project-chevron" name="chevron" />}
                      </button>
                    );
                  })}
                  {!project.services.length && <div className="nav-empty">No services configured in this nala.yml.</div>}
                </div>
              </section>
            );
          })}
          {!workspace.projects.length && workspace.needsConfig && <div className="nav-empty">Finish setup to add this folder's project.</div>}
          {!workspaceHydrating && !workspace.projects.length && !workspace.folder && <div className="nav-empty">Add a project folder to get started.</div>}
        </nav>

        <div className="sidebar-bottom">
          <span className="local-indicator">LOCAL MACHINE</span>
          <span className="sidebar-footnote">Each nala.yml is one project. Its services can run independently.</span>
        </div>
      </aside>

      <main className="main-area">
        <header className="topbar">
          <div className="breadcrumb">
            {activeView === 'jobs' ? <><span aria-current="page">JOBS</span><Icon name="chevron" /><strong>Scheduled jobs</strong></> : <>
              {selected ? <button className="breadcrumb-home" onClick={navigateHome} aria-label="Go to project overview" title="Project overview">PROJECTS</button> : <span aria-current="page">PROJECTS</span>}
              <Icon name="chevron" /><strong title={setupOpen ? workspace.folder : selectedProject?.folder || workspace.folder}>{selectedProject?.name ?? (setupOpen && workspace.folder ? folderName(workspace.folder) : 'Overview')}</strong>
              {selected && <><Icon name="chevron" /><span className="crumb-project">{selected.name}</span></>}
            </>}
          </div>
          <div className="topbar-actions">
            {(workspace.folder || workspace.projects.length > 0) && <span className="local-pill">This machine</span>}
            <button type="button" className="secondary-button docker-fix-button" onClick={fixDocker} disabled={dockerFixing} title="Fix Docker Desktop. It may restart and interrupt running containers." aria-label={dockerFixing ? 'Fixing Docker Desktop; it may restart and interrupt running containers.' : 'Fix Docker Desktop; it may restart and interrupt running containers.'}>
              <Icon name="refresh" />{dockerFixing ? 'Fixing Docker…' : 'Fix Docker'}
            </button>
            <div className="headless-api-control" role="group" aria-label="Headless API controls">
              <div className="headless-api-copy">
                <span
                  className={'headless-api-state' + (headlessAPIStatus?.running ? ' is-running' : '') + (headlessAPIError || headlessAPIStatus?.error ? ' has-error' : '')}
                  role="status"
                  aria-live="polite"
                  title={headlessAPIStatus?.address || '127.0.0.1:47653'}
                >
                  <i aria-hidden="true" />
                  <span>
                    Headless API · {headlessAPIAction === 'checking' ? 'Checking' : headlessAPIStatus?.running ? 'Running' : headlessAPIError || headlessAPIStatus?.error ? 'Unavailable' : 'Stopped'}
                  </span>
                </span>
                {headlessAPIStatus?.running && <small id="headless-api-stop-impact" className="headless-api-hint">Stopping also stops services it started</small>}
              </div>
              <button
                type="button"
                className="secondary-button headless-api-button"
                onClick={toggleHeadlessAPI}
                disabled={headlessAPIAction !== null}
                title={headlessAPIStatus?.running
                  ? 'Stop headless API at ' + headlessAPIStatus.address + '. Stopping also stops services it started.'
                  : 'Start headless API at ' + (headlessAPIStatus?.address || '127.0.0.1:47653')}
                aria-describedby={[
                  headlessAPIStatus?.running ? 'headless-api-stop-impact' : '',
                  headlessAPIError ? 'headless-api-error' : '',
                ].filter(Boolean).join(' ') || undefined}
              >
                {headlessAPIAction === 'checking' ? 'Checking…' : headlessAPIAction === 'start' ? 'Starting…' : headlessAPIAction === 'stop' ? 'Stopping…' : headlessAPIStatus ? headlessAPIStatus.running ? 'Stop API' : 'Start API' : 'Retry status'}
              </button>
            </div>
            <button className="icon-button" onClick={chooseFolder} title="Add project folder" aria-label="Add project folder" disabled={workspaceHydrating || busyAction === 'folder'}><Icon name="folder-plus" /></button>
          </div>
        </header>

        <div className="content-scroll">
          {error && <div className="message-banner error-banner" role="alert"><Icon name="warning" /><span>{error}</span><button onClick={() => setError('')} aria-label="Dismiss error"><Icon name="close" /></button></div>}
          {headlessAPIError && <div id="headless-api-error" className="message-banner error-banner" role="alert"><Icon name="warning" /><span>Headless API: {headlessAPIError}</span><button onClick={() => setHeadlessAPIError('')} aria-label="Dismiss headless API error"><Icon name="close" /></button></div>}
          {workspaceWarnings.length > 0 && <div className="message-banner error-banner" role="status" aria-live="polite"><Icon name="warning" /><span>Workspace warning: {workspaceWarnings.join(' ')}</span><button onClick={() => setWorkspaceWarnings([])} aria-label="Dismiss workspace warnings"><Icon name="close" /></button></div>}
          {notice && <div className="message-banner notice-banner" role="status"><Icon name="check" /><span>{notice}</span><button onClick={() => setNotice('')} aria-label="Dismiss notification"><Icon name="close" /></button></div>}
          {activeView === 'jobs' ? (
            <JobsView />
          ) : workspaceHydrating ? (
            <div className="workspace-loading-state" role="status" aria-live="polite"><Icon name="refresh" /><span>Restoring saved projects…</span></div>
          ) : (
            <>
          {!workspace.folder && !workspace.projects.length && <WelcomeScreen onChoose={chooseFolder} busy={busyAction === 'folder'} />}
          {workspace.folder && workspace.needsConfig && setupOpen && !selected && (
            <SetupScreen folder={workspace.folder} form={form} setForm={setForm} onSubmit={createConfig} busy={busyAction === 'config'} />
          )}
          {workspace.folder && workspace.needsConfig && selected && (
            <div className="pending-setup-banner" role="status">
              <span><strong>{folderName(workspace.folder)} needs setup</strong><small>Other projects and services keep running while you configure this folder.</small></span>
              <button className="secondary-button" onClick={resumeSetup}>Finish setup for {folderName(workspace.folder)}</button>
            </div>
          )}
          {workspace.folder && !workspace.needsConfig && workspace.projects.length === 0 && (
            <div className="empty-project-state">
              <div className="empty-glyph"><Icon name="server" /></div>
              <p className="eyebrow">NOTHING TO MANAGE</p>
              <h1>No project configured</h1>
              <p>Add a folder that contains <code>nala.yml</code> to monitor its configured project.</p>
              <button className="secondary-button" onClick={chooseFolder}><Icon name="folder-plus" /> Add project folder</button>
            </div>
          )}
          {workspace.projects.length > 0 && !serviceEntries.length && !workspace.needsConfig && (
            <div className="empty-project-state">
              <div className="empty-glyph"><Icon name="server" /></div>
              <p className="eyebrow">NO SERVICES</p>
              <h1>No services configured</h1>
              <p>Choose another project folder with configured services, or finish setup for the folder that needs it.</p>
              <button className="secondary-button" onClick={chooseFolder}><Icon name="folder-plus" /> Add project folder</button>
            </div>
          )}
          {workspace.needsConfig && !setupOpen && !selected && !serviceEntries.length && (
            <div className="empty-project-state">
              <div className="empty-glyph"><Icon name="folder-plus" /></div>
              <p className="eyebrow">SETUP PAUSED</p>
              <h1>Continue project setup</h1>
              <p><code>{folderName(workspace.folder)}</code> does not have a <code>nala.yml</code> yet.</p>
              <button className="secondary-button" onClick={resumeSetup}>Finish setup for {folderName(workspace.folder)}</button>
            </div>
          )}
          {serviceEntries.length > 0 && !selected && !setupOpen && (
            <ProjectOverview
              projects={workspace.projects}
              serviceStatuses={serviceStatuses}
              needsConfigFolder={workspace.needsConfig ? workspace.folder : ''}
              onSelectService={selectService}
              onResumeSetup={resumeSetup}
            />
          )}
          {selected && (
            <ProjectScreen
              project={selectedProject!}
              service={selected}
              details={details}
              busyAction={serviceActions[selected.id] ?? null}
              followLogs={followLogs}
              logScreenRef={logScreenRef}
              onRun={runService}
              onStop={stopService}
              onRefresh={() => void refreshDetails(selected.id).catch((caught) => setError(errorMessage(caught)))}
              onToggleFollow={() => setFollowLogs((value) => !value)}
            />
          )}
            </>
          )}
        </div>
      </main>

      {portConflict && selected && selected.id === portConflictServiceId && selectedProject && (
        <PortConflictDialog
          project={selectedProject}
          service={selected}
          owner={portConflict}
          error={conflictError}
          busy={serviceActions[selected.id] === 'terminate'}
          onCancel={() => { setPortConflict(null); setPortConflictServiceId(''); setConflictError(''); }}
          onConfirm={terminateAndRun}
        />
      )}
    </div>
  );
}

function ProjectOverview({
  projects, serviceStatuses, needsConfigFolder, onSelectService, onResumeSetup,
}: {
  projects: Project[];
  serviceStatuses: Record<string, ServiceStatus>;
  needsConfigFolder: string;
  onSelectService: (service: Project['services'][number]) => void;
  onResumeSetup: () => void;
}) {
  const projectIDs = projects.map((project) => project.id).join('\u0000');
  const [branchStates, setBranchStates] = useState<Record<string, OverviewProjectBranchState>>({});

  useEffect(() => {
    const projectIds = [...new Set(projectIDs.split('\u0000').filter(Boolean))];
    let active = true;
    const loadingStates: Record<string, OverviewProjectBranchState> = {};
    projectIds.forEach((projectId) => { loadingStates[projectId] = { projectId, type: 'loading' }; });
    setBranchStates(loadingStates);

    projectIds.forEach((projectId) => {
      GetProjectGitBranchState(projectId)
        .then((result) => {
          if (!active) return;
          const branchState: OverviewProjectBranchState = !result.available
            ? { projectId, type: 'not-git' }
            : !result.currentBranch
              ? { projectId, type: 'detached' }
              : { projectId, type: 'current', branch: result.currentBranch };
          setBranchStates((current) => ({ ...current, [projectId]: branchState }));
        })
        .catch(() => {
          if (active) setBranchStates((current) => ({ ...current, [projectId]: { projectId, type: 'error' } }));
        });
    });

    return () => { active = false; };
  }, [projectIDs]);

  return (
    <section className="overview-screen" aria-labelledby="overview-title">
      <header className="overview-heading">
        <p className="eyebrow">LOCAL WORKSPACE</p>
        <h1 id="overview-title">Project overview</h1>
        <p>Select a process to inspect its runtime and output.</p>
      </header>
      {needsConfigFolder && (
        <div className="pending-setup-banner" role="status">
          <span><strong>{folderName(needsConfigFolder)} needs setup</strong><small>Its nala.yml has not been created. Other projects and services keep running.</small></span>
          <button className="secondary-button" onClick={onResumeSetup}>Finish setup for {folderName(needsConfigFolder)}</button>
        </div>
      )}
      <div className="overview-service-list" role="group" aria-label="Loaded project processes">
        {projects.flatMap((project) => project.services.map((service) => {
          const status = serviceStatuses[service.id];
          const owner = status?.portOwner;
          const ownerMatchesService = owner?.managedProjectId === project.id && owner?.managedServiceId === service.id;
          const portConflict = Boolean(owner && !ownerMatchesService);
          const live = Boolean(status?.running || ownerMatchesService);
          const livePID = status?.pid || (ownerMatchesService ? owner?.pid ?? 0 : 0);
          const stateLabel = status
            ? live
              ? `Running · PID ${livePID}${portConflict && owner ? ` · port held by ${owner.name} · PID ${owner.pid}` : ''}`
              : owner
                ? `Port in use · ${owner.name} · PID ${owner.pid}`
                : 'Stopped'
            : 'Checking status';
          const branchState = branchStates[project.id] ?? { projectId: project.id, type: 'loading' as const };

          return (
            <button key={`${project.id}:${service.id}`} className="overview-service" onClick={() => onSelectService(service)} aria-label={`${project.name}, ${service.name}, ${service.port ? `port ${service.port}` : 'no port check'}, ${stateLabel}`}>
              <span className="overview-process-project" title={project.folder}>{project.name}</span>
              <OverviewProjectBranch branchState={branchState} />
              <strong className="overview-process-name">{service.name}</strong>
              <small className="overview-process-port">{service.port ? `PORT ${service.port}` : 'NO PORT CHECK'}</small>
              <span className={`overview-service-status${live ? ' live' : ''}`}><i aria-hidden="true" />{stateLabel}</span>
              <Icon name="chevron" />
            </button>
          );
        }))}
      </div>
    </section>
  );
}

type OverviewProjectBranchState =
  | { projectId: string; type: 'loading' | 'not-git' | 'detached' | 'error' }
  | { projectId: string; type: 'current'; branch: string };

function OverviewProjectBranch({ branchState: currentState }: { branchState: OverviewProjectBranchState }) {
  const branchLabel = currentState.type === 'loading'
    ? 'Loading branch...'
    : currentState.type === 'current'
      ? currentState.branch
      : currentState.type === 'not-git'
        ? 'Not a Git repository'
        : currentState.type === 'detached'
          ? 'Detached HEAD'
          : 'Branch unavailable';

  return (
    <div
      className={`overview-branch-status${currentState.type === 'current' ? ' has-branch' : ` is-${currentState.type}`}`}
      role="status"
      aria-live="polite"
      aria-busy={currentState.type === 'loading'}
    >
      <span className="overview-branch-label">BRANCH</span>
      <code title={currentState.type === 'current' ? currentState.branch : undefined}>{branchLabel}</code>
    </div>
  );
}

function WelcomeScreen({ onChoose, busy }: { onChoose: () => void; busy: boolean }) {
  return (
    <section className="welcome-screen">
      <div className="welcome-content">
        <div className="welcome-emblem"><Icon name="terminal" /></div>
        <p className="eyebrow">A CLEAR VIEW OF WHAT'S RUNNING</p>
        <h1>Your project,<br /><em>under control.</em></h1>
        <p className="welcome-copy">Choose a project folder to monitor each configured service, read its output, and start or stop it from one quiet place.</p>
        <button className="primary-button welcome-button" onClick={onChoose} disabled={busy}>
          <Icon name="folder-plus" /> {busy ? 'Opening folder…' : 'Choose project folder'}
        </button>
        <div className="welcome-note"><span className="note-line" /> Looks for <code>nala.yml</code> at the folder root</div>
      </div>
      <div className="welcome-footer"><span>LOCAL PROCESS MONITOR</span><span>ONE PROJECT PER CONFIG</span></div>
    </section>
  );
}

function SetupScreen({
  folder, form, setForm, onSubmit, busy,
}: {
  folder: string;
  form: CreateProjectInput;
  setForm: Dispatch<SetStateAction<CreateProjectInput>>;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  busy: boolean;
}) {
  const update = (key: keyof CreateProjectInput, value: string) => setForm((current) => ({ ...current, [key]: value }));
  return (
    <section className="setup-layout">
      <div className="setup-intro">
        <div className="setup-icon"><Icon name="folder-plus" /></div>
        <p className="eyebrow">FIRST RUN</p>
        <h1>Give this workspace<br />a starting point.</h1>
        <p>There’s no <code>nala.yml</code> here yet. Configure how to run this folder as a project named <strong>{folderName(folder)}</strong>.</p>
        <div className="setup-location"><Icon name="folder" /><span>{folder}</span></div>
      </div>

      <form className="setup-card" onSubmit={onSubmit}>
        <div className="setup-card-head"><div><span className="eyebrow">NEW CONFIGURATION</span><h2>Project setup</h2></div><span className="config-file-badge">nala.yml</span></div>
        <label className="field-label" htmlFor="project-cwd">Working directory</label>
        <input id="project-cwd" className="text-field mono-field" value={form.cwd} onChange={(event) => update('cwd', event.target.value)} placeholder="." required autoComplete="off" />
        <p className="field-help">Relative to the folder you chose, or an absolute path.</p>
        <label className="field-label" htmlFor="project-run">Run command</label>
        <input id="project-run" className="text-field mono-field" value={form.run} onChange={(event) => update('run', event.target.value)} placeholder="go run ." required autoComplete="off" />
        <label className="field-label" htmlFor="project-port">Port <span>OPTIONAL</span></label>
        <input id="project-port" className="text-field mono-field" value={form.port} onChange={(event) => update('port', event.target.value)} placeholder="Auto-detect from command" type="number" min="1" max="65535" />
        <p className="field-help">A clear port flag or common dev-server default is detected when this is blank.</p>
        <div className="config-preview"><span>CREATES</span><code>{folderName(folder)} · nala.yml · cwd · run · port</code></div>
        <button className="primary-button setup-submit" type="submit" disabled={busy}>{busy ? 'Creating config…' : 'Create nala.yml'}</button>
      </form>
    </section>
  );
}

function ProjectScreen({
  project, service, details, busyAction, followLogs, logScreenRef, onRun, onStop, onRefresh, onToggleFollow,
}: {
  project: Project;
  service: Project['services'][number];
  details: ProjectDetails | null;
  busyAction: ServiceAction | null;
  followLogs: boolean;
  logScreenRef: RefObject<HTMLDivElement | null>;
  onRun: () => void;
  onStop: () => void;
  onRefresh: () => void;
  onToggleFollow: () => void;
}) {
  const owner = details?.portOwner ?? null;
  const ownerMatchesService = owner?.managedProjectId === project.id && owner?.managedServiceId === service.id;
  const running = Boolean(details?.running || ownerMatchesService);
  const runningPID = details?.pid || (ownerMatchesService ? owner?.pid ?? 0 : 0);
  const portConflict = owner !== null && !ownerMatchesService;
  const portOccupied = !running && owner !== null;
  const configuredPort = service.port ?? details?.port ?? null;
  // The manager reports a service as running once its process tree is spawned.
  // A wrapped run command such as `go run` may compile silently before it binds
  // the configured port, so a spawned process without a listener is still starting.
  const waitingForPort = Boolean(running && configuredPort && owner === null && busyAction !== 'run');
  const lines = details?.logLines ?? [];
  const isBusy = busyAction !== null || details === null;
  const processState = !details ? 'checking' : busyAction === 'run' ? 'starting' : busyAction === 'stop' || busyAction === 'terminate' ? 'stopping' : waitingForPort ? 'waiting-for-port' : running ? 'running' : portOccupied ? 'port-in-use' : 'stopped';
  const processStateLabel = processState === 'checking' ? 'Checking process' : processState === 'starting' ? 'Starting process' : processState === 'stopping' ? 'Stopping process' : processState === 'waiting-for-port' ? `Starting · waiting for port ${configuredPort}` : running ? portConflict ? 'Running · port conflict' : 'Running' : portOccupied ? 'Port in use' : 'Stopped';
  const processDetail = !details ? 'Reading process state' : processState === 'waiting-for-port' ? runningPID > 0 ? `PID ${runningPID} · nothing listening on port ${configuredPort} yet` : `Waiting for the service to bind port ${configuredPort}` : running ? portConflict && owner ? `PID ${runningPID} · configured port held by ${owner.name} · PID ${owner.pid}` : `PID ${runningPID}` : portOccupied && owner ? `${owner.name} · PID ${owner.pid} · not matched to this service` : 'No managed process';
  const portDetail = owner ? `${owner.name} · PID ${owner.pid}` : waitingForPort ? `Waiting for the service to bind :${configuredPort}` : configuredPort ? 'Available' : 'Port check is not configured';
  const statusTone = waitingForPort ? ' waiting' : running || portOccupied ? ' live' : '';
  const logFooterLabel = waitingForPort ? 'WAITING FOR OUTPUT' : running ? 'STREAM ACTIVE' : 'STREAM IDLE';
  return (
    <div className="project-screen">
      <section className="log-panel" aria-label={`${project.name} ${service.name} log stream`}>
        <div className="log-panel-head">
          <div className="log-title"><Icon className="log-terminal-icon" name="terminal" /><div><h2>Output stream</h2><p>{details?.logPath ?? service.logPath}</p></div></div>
          <div className="log-controls">
            <span className="log-count">{details ? `${lines.length} lines · ${formatBytes(details.logSize)}` : 'Loading log…'}</span>
            <button className={`follow-button${followLogs ? ' following' : ''}`} onClick={onToggleFollow} aria-pressed={followLogs}><span className="follow-dot" />{followLogs ? 'Following' : 'Follow logs'}</button>
          </div>
        </div>
        <div ref={logScreenRef} className="log-screen" role="log" aria-live="off" aria-relevant="additions text">
          {lines.length ? lines.map((line, index) => (
            <div className="log-line" key={`${index}-${line}`}><span className="line-number">{String(index + 1).padStart(3, '0')}</span><span className="line-text">{displayLogLine(line) || ' '}</span></div>
          )) : (
            <div className="log-empty"><div className="log-empty-mark"><Icon name="terminal" /></div><strong>No output yet</strong><span>{running ? 'Waiting for the service to write its first line.' : portOccupied ? 'A process owns the configured port, but this session did not start it and cannot capture its output.' : 'Run this service to start capturing its output.'}</span></div>
          )}
        </div>
        <div className="log-panel-foot"><span><i className={waitingForPort ? 'foot-waiting' : running ? 'foot-live' : ''} />{logFooterLabel}</span><span>Live output · latest 250 lines</span></div>
      </section>

      <section className="project-info" aria-label="Project information">
        <div className="project-heading">
          <div className="project-heading-copy">
            <p className="eyebrow">PROJECT / {project.name}</p>
            <div className="project-title-row">
              <span className={`large-status-dot${waitingForPort ? ' waiting' : running || portOccupied ? ' live' : details ? ' stopped' : ' checking'}`} aria-hidden="true" />
              <div className="project-title-copy">
                <h1>{service.name}</h1>
                <div className={`process-status${statusTone}`} role="status" aria-live="polite">
                  <strong>{processStateLabel}</strong>
                  <span>{processDetail}</span>
                </div>
              </div>
            </div>
            <p className="project-folder-path" title={project.folder}>{displayFolderPath(project.folder)}</p>
            <p className="run-command"><Icon name="terminal" /><span>Run command</span><code title={service.run}>{service.run}</code></p>
          </div>
          <div className="project-actions">
            <button className="icon-button refresh-button" onClick={onRefresh} title="Refresh service" aria-label="Refresh service"><Icon name="refresh" /></button>
            {!details ? (
              <button className="secondary-button" disabled><Icon name="refresh" />Checking process…</button>
            ) : running ? (
              <button className="stop-button" onClick={onStop} disabled={isBusy}><Icon name="stop" />{busyAction === 'stop' || busyAction === 'terminate' ? 'Stopping…' : 'Stop service'}</button>
            ) : (
              <button className="run-button" onClick={onRun} disabled={isBusy}><Icon name="play" />{busyAction === 'run' ? 'Starting…' : 'Run service'}</button>
            )}
          </div>
        </div>

        <div className="project-meta" aria-label="Project details">
          <div className="project-meta-item">
            <span>PORT</span>
            <strong>{service.port ? `:${service.port}` : 'Not configured'}</strong>
            <small>{portDetail}</small>
          </div>
          <div className="project-meta-item">
            <span>WORKING DIRECTORY</span>
            <code title={service.cwd}>{service.cwd}</code>
          </div>
        </div>

        <ProjectBranchControl key={project.id} project={project} />
      </section>
    </div>
  );
}

function ProjectBranchControl({ project }: { project: Project }) {
  const [branchState, setBranchState] = useState<GitBranchState | null>(null);
  const [selectedBranch, setSelectedBranch] = useState('');
  const [loading, setLoading] = useState(true);
  const [switching, setSwitching] = useState(false);
  const [syncing, setSyncing] = useState(false);
  const [syncingBoth, setSyncingBoth] = useState(false);
  const [error, setError] = useState('');
  const [status, setStatus] = useState('');
  const [syncBothError, setSyncBothError] = useState('');
  const [syncBothStatus, setSyncBothStatus] = useState('');
  const requestVersion = useRef(0);
  const projectId = project.id;

  const refreshBranchState = useCallback(async () => {
    const version = ++requestVersion.current;
    setLoading(true);
    setError('');
    setStatus('');
    setSyncBothError('');
    setSyncBothStatus('');

    try {
      const next = await GetProjectGitBranchState(projectId);
      if (requestVersion.current !== version) return;
      setBranchState(next);
      setSelectedBranch(next.currentBranch || next.branches[0] || '');
    } catch (caught) {
      if (requestVersion.current !== version) return;
      setBranchState(null);
      setSelectedBranch('');
      setError(`Couldn't load Git branches: ${errorMessage(caught)}`);
    } finally {
      if (requestVersion.current === version) setLoading(false);
    }
  }, [projectId]);

  useEffect(() => {
    setBranchState(null);
    setSelectedBranch('');
    setError('');
    setStatus('');
    setSwitching(false);
    setSyncing(false);
    setSyncingBoth(false);
    setSyncBothError('');
    setSyncBothStatus('');
    void refreshBranchState();
    return () => { requestVersion.current += 1; };
  }, [refreshBranchState]);

  const branchOptions = branchState?.available
    ? Array.from(new Set([branchState.currentBranch, ...branchState.branches].filter(Boolean)))
    : [];
  const canSwitch = Boolean(
    branchState?.available
    && !loading
    && !switching
    && !syncing
    && !syncingBoth
    && selectedBranch
    && selectedBranch !== branchState.currentBranch,
  );
  const canSync = Boolean(
    branchState?.available
    && branchState.currentBranch
    && !loading
    && !switching
    && !syncing
    && !syncingBoth,
  );
  const canSyncBoth = Boolean(
    branchState?.available
    && branchState.currentBranch
    && !loading
    && !switching
    && !syncing
    && !syncingBoth,
  );

  const switchBranch = async () => {
    if (!branchState?.available || !canSwitch) return;

    const targetBranch = selectedBranch;
    const version = requestVersion.current;
    setSwitching(true);
    setError('');
    setStatus(`Switching to ${targetBranch}…`);

    try {
      let switchedState: GitBranchState;
      try {
        switchedState = await SwitchProjectGitBranch(projectId, targetBranch);
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setError(`Could not switch to ${targetBranch}: ${errorMessage(caught)}`);
        setStatus('');
        return;
      }

      if (requestVersion.current !== version) return;
      setBranchState(switchedState);
      setSelectedBranch(switchedState.currentBranch || switchedState.branches[0] || '');

      try {
        const refreshed = await GetProjectGitBranchState(projectId);
        if (requestVersion.current !== version) return;
        setBranchState(refreshed);
        setSelectedBranch(refreshed.currentBranch || refreshed.branches[0] || '');
        setStatus(`Switched to ${refreshed.currentBranch || switchedState.currentBranch || targetBranch}.`);
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setError(`Switched to ${switchedState.currentBranch || targetBranch}, but couldn't refresh branch details: ${errorMessage(caught)}`);
        setStatus('');
      }
    } finally {
      if (requestVersion.current === version) setSwitching(false);
    }
  };

  const syncWithMain = async () => {
    if (!canSync || !branchState?.currentBranch) return;

    const checkedOutBranch = branchState.currentBranch;
    const version = requestVersion.current;
    setSyncing(true);
    setError('');
    setStatus('Syncing the checked-out branch with main…');

    try {
      let syncedState: GitBranchState;
      try {
        syncedState = await SyncProjectGitWithMain(projectId);
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setError(`Could not sync ${checkedOutBranch} with main: ${errorMessage(caught)}`);
        setStatus('');
        return;
      }

      if (requestVersion.current !== version) return;
      setBranchState(syncedState);
      setSelectedBranch(syncedState.currentBranch || syncedState.branches[0] || '');

      try {
        const refreshed = await GetProjectGitBranchState(projectId);
        if (requestVersion.current !== version) return;
        setBranchState(refreshed);
        setSelectedBranch(refreshed.currentBranch || refreshed.branches[0] || '');
        setStatus(`Synced ${refreshed.currentBranch || syncedState.currentBranch || checkedOutBranch} with main.`);
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setError(`Synced ${syncedState.currentBranch || checkedOutBranch} with main, but couldn't refresh branch details: ${errorMessage(caught)}`);
        setStatus('');
      }
    } finally {
      if (requestVersion.current === version) setSyncing(false);
    }
  };

  const syncBothBranches = async () => {
    if (!canSyncBoth || !branchState?.currentBranch) return;

    const version = requestVersion.current;
    setSyncingBoth(true);
    setSyncBothError('');
    setSyncBothStatus('Syncing both branches to the latest main…');

    try {
      let syncedState: GitBranchState;
      try {
        syncedState = await SyncProjectGitBranchesWithLatestMain(projectId);
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setSyncBothError(`Could not sync both branches: ${errorMessage(caught)}`);
        setSyncBothStatus('');
        return;
      }

      if (requestVersion.current !== version) return;
      setBranchState(syncedState);
      setSelectedBranch(syncedState.currentBranch || syncedState.branches[0] || '');

      try {
        const refreshed = await GetProjectGitBranchState(projectId);
        if (requestVersion.current !== version) return;
        setBranchState(refreshed);
        setSelectedBranch(refreshed.currentBranch || refreshed.branches[0] || '');
        setSyncBothStatus('Synced both branches to the latest main.');
      } catch (caught) {
        if (requestVersion.current !== version) return;
        setSyncBothError(`Synced both branches, but couldn't refresh branch details: ${errorMessage(caught)}`);
        setSyncBothStatus('');
      }
    } finally {
      if (requestVersion.current === version) setSyncingBoth(false);
    }
  };

  return (
    <section className="branch-control" aria-labelledby="branch-control-title">
      <div className="branch-control-summary">
        <div className="branch-control-title-group">
          <p className="eyebrow">PROJECT REPOSITORY</p>
          <h2 id="branch-control-title">Git branch</h2>
        </div>
        {branchState?.available && branchState.repositoryRoot && (
          <p className="branch-repository" title={branchState.repositoryRoot}>
            <span>Repository</span>
            <code>{displayFolderPath(branchState.repositoryRoot)}</code>
          </p>
        )}
      </div>

      {loading ? (
        <p className="branch-message" role="status" aria-live="polite">Loading local branches…</p>
      ) : branchState && !branchState.available ? (
        <p className="branch-message" role="status" aria-live="polite">
          Branch switching is unavailable because this folder is outside a Git working tree.
        </p>
      ) : branchState ? (
        <>
          <div className="branch-control-row">
            <label htmlFor="project-branch-select">Switch to</label>
            <select
              id="project-branch-select"
              className="branch-select"
              value={selectedBranch}
              onChange={(event) => {
                setSelectedBranch(event.target.value);
                setError('');
                setStatus('');
              }}
              disabled={loading || switching || syncing || syncingBoth || !branchOptions.length}
              aria-describedby="project-branch-feedback"
            >
              {!branchOptions.length && <option value="">No local branches found</option>}
              {branchOptions.map((branch) => <option key={branch} value={branch}>{branch}</option>)}
            </select>
            <div className="branch-control-actions">
              <button className="secondary-button branch-switch-button" type="button" onClick={() => void switchBranch()} disabled={!canSwitch}>
                {switching ? 'Switching…' : 'Switch branch'}
              </button>
              <button
                className="secondary-button branch-sync-button"
                type="button"
                onClick={() => void syncWithMain()}
                disabled={!canSync}
                aria-busy={syncing}
                aria-describedby="project-branch-feedback"
              >
                {syncing ? 'Syncing…' : 'Sync with main'}
              </button>
            </div>
          </div>
          <div className="branch-control-actions branch-control-actions-full">
            <button
              className="secondary-button branch-both-sync-button"
              type="button"
              onClick={() => void syncBothBranches()}
              disabled={!canSyncBoth}
              aria-busy={syncingBoth}
              aria-describedby="project-branch-both-feedback"
            >
              {syncingBoth ? 'Syncing both branches…' : 'Sync both branches to latest main'}
            </button>
          </div>
          <p
            id="project-branch-feedback"
            className={`branch-message${error ? ' branch-message-error' : status ? ' branch-message-success' : ''}`}
            role={error ? 'alert' : 'status'}
            aria-live={error ? 'assertive' : 'polite'}
          >
            {error || status || (branchState.currentBranch ? '' : 'No branch is currently checked out. Sync with main requires a named local branch.')}
          </p>
          <p
            id="project-branch-both-feedback"
            className={`branch-message${syncBothError ? ' branch-message-error' : syncBothStatus && !syncingBoth ? ' branch-message-success' : ''}`}
            role={syncBothError ? 'alert' : 'status'}
            aria-live={syncBothError ? 'assertive' : 'polite'}
            aria-busy={syncingBoth}
          >
            {syncBothError || syncBothStatus || (branchState.currentBranch ? '' : 'Syncing both branches requires a named local branch.')}
          </p>
        </>
      ) : (
        <div className="branch-load-error">
          <p className="branch-message branch-message-error" role="alert" aria-live="assertive">
            {error || "Branch information couldn't be loaded."}
          </p>
          <button className="secondary-button branch-retry-button" type="button" onClick={() => void refreshBranchState()}>
            Retry branch status
          </button>
        </div>
      )}
    </section>
  );
}

function PortConflictDialog({
  project, service, owner, error, busy, onCancel, onConfirm,
}: {
  project: Project;
  service: Project['services'][number];
  owner: ProcessIdentity;
  error: string;
  busy: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => { if (event.key === 'Escape' && !busy) onCancel(); };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [busy, onCancel]);

  return (
    <div className="dialog-scrim" onMouseDown={(event) => { if (event.target === event.currentTarget && !busy) onCancel(); }}>
      <section className="conflict-dialog" role="dialog" aria-modal="true" aria-labelledby="conflict-title">
        <div className="dialog-topline"><span className="warning-icon"><Icon name="warning" /></span><button className="dialog-close" onClick={onCancel} aria-label="Cancel" disabled={busy}><Icon name="close" /></button></div>
        <p className="eyebrow">PORT CONFLICT</p>
        <h2 id="conflict-title">Port {service.port ?? 'configured for this service'} is already in use.</h2>
        <p className="dialog-copy">Nala Ctrl found a process listening on this port. Stop this process and run <strong>{service.name}</strong> in <strong>{project.name}</strong>?</p>
        <div className="process-identity">
          <div className="process-avatar"><Icon name="terminal" /></div>
          <div className="process-copy"><strong>{owner.name}</strong><span>{owner.managedProject || owner.managedService ? `Managed ${owner.managedProject || 'project'}${owner.managedService ? ` · ${owner.managedService}` : ''}` : 'Existing process on this machine'}</span></div>
          <div className="process-pid"><span>PID</span><strong>{owner.pid}</strong></div>
        </div>
        {!owner.canTerminate && <div className="cannot-terminate"><Icon name="warning" />{owner.terminationNote || 'This process cannot be terminated safely.'}</div>}
        {error && <div className="dialog-error" role="alert">{error}</div>}
        <div className="dialog-actions"><button className="secondary-button" onClick={onCancel} disabled={busy}>Cancel</button><button className="danger-button" onClick={onConfirm} disabled={busy || !owner.canTerminate}><Icon name="stop" />{busy ? 'Stopping process…' : 'Stop process & run'}</button></div>
        <p className="dialog-footnote">The process identity is checked again before it is stopped.</p>
      </section>
    </div>
  );
}

export default App;
