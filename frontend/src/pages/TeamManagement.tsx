import React from 'react';
import { useParams, useNavigate } from 'react-router-dom';
import { appNavigatePath } from '../config';
import TeamsTab from './TeamsTab';
import Repositories from './Repositories';
import ArchitectureTab from './ArchitectureTab';
import './TeamManagement.css';

type TeamTab = 'departments' | 'repositories' | 'architecture';

function TeamManagement() {
  const { tab } = useParams<{ tab: TeamTab }>();
  const navigate = useNavigate();

  const activeTab: TeamTab = (tab as TeamTab) || 'departments';

  const setActiveTab = (t: TeamTab) => {
    navigate(appNavigatePath(`/admin/teams/${t}`), { replace: true });
  };

  const getTabClassName = (t: TeamTab) =>
    `code-team-tab${activeTab === t ? ' code-team-tab--active' : ''}`;

  const pageClassName =
    activeTab === 'architecture'
      ? 'code-team-page code-team-page--full-height'
      : 'code-team-page';

  return (
    <div className={pageClassName}>
      <div className="code-team-tabs">
        <button type="button" onClick={() => setActiveTab('departments')} className={getTabClassName('departments')}>
          部门管理
        </button>
        <button type="button" onClick={() => setActiveTab('repositories')} className={getTabClassName('repositories')}>
          代码仓管理
        </button>
        <button type="button" onClick={() => setActiveTab('architecture')} className={getTabClassName('architecture')}>
          架构元素
        </button>
      </div>

      <div className="code-team-body">
        {activeTab === 'departments' && <TeamsTab />}
        {activeTab === 'repositories' && <Repositories />}
        {activeTab === 'architecture' && <ArchitectureTab />}
      </div>
    </div>
  );
}

export default TeamManagement;
